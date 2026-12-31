#!/bin/sh
# Build and run the integrated Hub as a user service.
set -eu
umask 077

usage() {
    cat <<'EOF'
Usage: scripts/hub-server.sh install | update | restart | status | recover | uninstall | auto-install | auto-uninstall | auto-once

forward-setup | forward-status   Configure or check the dedicated forwarding account as root.
install    Build HEAD, install the CLI and skill, and start the Hub service.
           Set GUILDBOTICS_CODE_HOST_DATA_DIR to the absolute path of the code host's data
           (the first start creates it), and GUILDBOTICS_HUB_SIGNING_IDENTITY
           to the code signing identity on macOS. Set GUILDBOTICS_HUB_STORAGE to an
           absolute path to keep builds and backups on another disk.
update     Build HEAD, back up the Hub's records, rehearse the upgrade, and switch builds.
restart    Let in-flight work finish, then start the current build again.
status     Show the Hub service and its last exit.
recover    Resume an interrupted update or return to the previous build.
uninstall  Let in-flight work finish and remove the Hub service.
auto-install    Register automatic updates that follow releases.
auto-uninstall  Stop and unregister automatic updates.
auto-once       Run one automatic update inspection (also used by tests).

Run as the Hub owner in Git Bash on Windows, in a desktop session on macOS,
or with systemd --user on Linux.
Set GUILDBOTICS_HUB_INSTANCE to run a separate Hub copy beside the Hub.
EOF
}
fail() { printf '%s\n' "$*" >&2; exit 1; }
quote() { printf "'%s'" "$(printf '%s' "$1" | sed "s/'/'\\\\''/g")"; }
action=${1:-help}
[ "$#" -le 1 ] || fail "No options are accepted."
case "$action" in
    forward-setup|forward-status) exec sh "$(dirname "$0")/hub-accept.sh" "$action" ;;
    -h|--help|help) usage; exit 0 ;;
    install|update|restart|status|recover|uninstall|auto-install|auto-uninstall|auto-once) ;;
    *) usage >&2; exit 2 ;;
esac
os=$(uname -s)
case "$os" in
    Darwin|Linux) ;;
    MINGW*|MSYS*) os=Windows ;;
    *) fail "Supported systems: macOS, Linux and Windows (Git Bash)." ;;
esac
ext=
native() {
    if [ "$os" = Windows ] && [ -n "$1" ]; then cygpath -am "$1"
    else printf '%s\n' "$1"; fi
}

repo=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd -P)
# A Hub copy, for verifying updates beside the Hub, has its own agents and state.
instance=${GUILDBOTICS_HUB_INSTANCE:-}
case "$instance" in
    # "update" would take the Hub's own automatic update agent and log.
    *[!a-z0-9-]*|update) fail "GUILDBOTICS_HUB_INSTANCE must be lowercase letters, digits and hyphens, other than \"update\"." ;;
esac
# Guidance runs this checkout's script for this Hub, whatever the shell sets.
if [ -n "$instance" ]; then self="env GUILDBOTICS_HUB_INSTANCE=$instance"
else self="env -u GUILDBOTICS_HUB_INSTANCE"; fi
self="$self $(quote "$repo/scripts/hub-server.sh")"
check_build_tools() {
    node --version | grep -Eq '^v24\.' || fail "Node.js 24 must be in PATH."
    npm --version >/dev/null || fail "Install npm."
    git --version >/dev/null || fail "Install Git (Git for Windows on Windows)."
    # Without a download: the Go in PATH must build go.mod itself.
    (cd "$repo" && GOTOOLCHAIN=local go list -m >/dev/null) ||
        fail "Put Go $(sed -n 's/^go //p' "$repo/go.mod") or later in PATH."
}
label=local.guildbotics${instance:+.$instance}
if [ "$os" = Windows ]; then
    ext=.exe
    service="scheduled task"
    profile=$(cygpath -au "$USERPROFILE")
    : "${HOME:=$profile}"
    export HOME
    hub=$profile/.guildbotics-hub/Hub${instance:+-$instance}
    agent_file=$hub/task.env
    logs=$hub/logs/guildbotics
    win() {
        powershell.exe -NoProfile -NonInteractive -ExecutionPolicy Bypass -File "$(cygpath -aw "$repo/scripts/hub-server.ps1")" "$1" "$(cygpath -aw "${3:-$hub}")" "${2:-hub}" "$(cygpath -aw "$repo")"
    }
    if [ "$action" = status ]; then win status; exit; fi
    if [ "$action" = install ]; then
        check_build_tools
        [ "$(go env GOARCH)" = amd64 ] && [ "$(go env CGO_ENABLED)" = 1 ] &&
            "$(go env CC)" --version >/dev/null || fail "Use Go amd64 and a C compiler (MinGW-w64 gcc) with cgo enabled."
        win preflight || fail "Enable hardware virtualization and Windows Hypervisor Platform, then restart."
    fi
    win secure
elif [ "$os" = Linux ]; then
    if [ "$action" = install ]; then
        sleep_targets="sleep.target suspend.target hibernate.target hybrid-sleep.target"
        for unit in $sleep_targets; do
            state=$(systemctl show --property=UnitFileState --value "$unit") &&
                [ "$state" = masked ] ||
                fail "The Hub requires $unit to be masked. Run as root: systemctl mask $sleep_targets"
        done
    fi
    : "${XDG_CONFIG_HOME:=$HOME/.config}" "${XDG_STATE_HOME:=$HOME/.local/state}" "${LANG:=C.UTF-8}"
    case "$XDG_STATE_HOME:$XDG_CONFIG_HOME" in /*:/*) ;; *) fail "XDG directories must be absolute paths." ;; esac
    case "$XDG_CONFIG_HOME$XDG_STATE_HOME$LANG$repo" in
        *'
'*) fail "Paths and environment settings must not contain line breaks." ;;
    esac
    export XDG_CONFIG_HOME XDG_STATE_HOME LANG
    service="systemd unit"
    hub=$XDG_STATE_HOME/guildbotics/Hub${instance:+-$instance}
    units=$XDG_CONFIG_HOME/systemd/user
    target=$label.service
    agent_file=$units/$target
    logs=$hub/logs/guildbotics
    if [ "$action" = status ]; then exec systemctl --user status "$target"; fi
else
    service=LaunchAgent
    domain=gui/$(id -u)
    target=$domain/$label
    agent_file=$HOME/Library/LaunchAgents/$label.plist
    logs=$HOME/Library/Logs/guildbotics${instance:+-$instance}
    hub="$HOME/Library/Application Support/GuildBotics/Hub${instance:+-$instance}"
    if [ "$action" = status ]; then exec launchctl print "$target"; fi
fi
log=$logs.log
builds=$hub/builds
# launchd runs a signed copy of the active build at one fixed path, so macOS
# keeps the Documents folder access it granted to that path. The copy is the
# only record of the active build: it names the source tree it was built from.
current=$builds/current$ext
# During an update, the copy that ran before it: what a rollback restores.
pending=$builds/update-from$ext
next=$builds/update-to$ext
journal=$builds/update-files.list
signing=$hub/signing-identity
# Source trees, Go's caches, backups and the rehearsal: large, and rewritten
# by every update. GUILDBOTICS_HUB_STORAGE moves them; what launchd runs stays.
storage=$hub
sources=$builds
backups=$hub/backups
# Never the lock: however the storage path is spelled, removing this keeps it.
scratch=$storage/update-files

# The loop invokes update, which acquires its own operation lock.
if [ "$action" = auto-once ]; then exec "$current" server hub-auto-update --checkout "$repo" --once; fi

# Use one lock for the build pointer, backup rotation and service changes.
mkdir -p "$builds"
lock=$hub/operation
# The shell and its children keep descriptor 9 open through the switch.
# The OS releases it on exit, including an abrupt shutdown. macOS ships
# flock(2) via Perl, Linux has the util-linux command.
hold_switch() {
    case "$os" in
        Linux) flock -n 9 ;;
        Darwin) perl -MFcntl=:flock -e 'flock(STDIN, LOCK_EX | LOCK_NB) or exit 1' <&9 ;;
    esac
}
take_over() {
    [ "$action" = recover ] || return 1
    # An unmarked operation may be snapshot cleanup or still starting.
    set -- "$lock"/live.*.owner
    [ "$#" = 1 ] && [ -d "$1" ] || return 1
    if [ "$os" = Windows ]; then win released hub "${1%.owner}" || return 1
    else hold_switch 9<"${1%.owner}" || return 1; fi
    # Claim exactly the observed generation. Two recoveries cannot both win.
    rmdir "$1"
}
resumed=false
if ! mkdir "$lock" 2>/dev/null; then
    take_over || fail "Another Hub operation holds $lock. Wait for it to finish and try again."
    resumed=true
fi
owner=
stage=setup
failure_hint=
if [ "$os" = Windows ]; then
    # A running updater may still hold an earlier image. Retry on every operation.
    rm -f "$current".old-* 2>/dev/null || :
fi
finish() {
    if [ "$1" -ne 0 ]; then
        running=$("$current" server hub-probe --source 2>/dev/null || true)
        message="$(date -u +%FT%TZ): Hub $action failed during $stage (exit $1, active revision: ${running##*/}, requested revision: ${revision:-unknown})."
        printf '%s\n' "$message" >"$hub/last-failure" || true
        printf '%s\n' "${failure_hint:-$message}" >&2 || true
    fi
    # The next operation shares the scratch directory: clear it before unlocking.
    rm -rf "$scratch" || :
    if [ -n "$owner" ]; then
        rmdir "$owner" || return 1
        exec 9>&-
    fi
    rm -rf "$lock"
}
trap 'finish "$?"' 0
trap 'exit 130' INT
trap 'exit 143' HUP TERM
if [ "$action" = update ] || [ "$action" = recover ]; then
    live=$(mktemp "$lock/live.XXXXXXXX")
    exec 9>>"$live"
    hold_switch
    mkdir "$live.owner"
    owner=$live.owner
fi

# Only read the Environment lines generated here. Never source unit content.
unit_escape() { printf '%s' "$1" | sed 's/\\/\\\\/g; s/"/\\"/g; s/%/%%/g'; }
unit_env() { printf 'Environment="%s=%s"\n' "$1" "$(unit_escape "$2")"; }
unit_setting() {
    sed -n "s/^Environment=\"$1=\\(.*\\)\"$/\\1/p" "$agent_file" |
        sed 's/%%/%/g; s/\\\(["\\]\)/\1/g' | grep .
}
write_unit() {
    mkdir -p "$units" "$(dirname "$log")" || return
    {
        printf '[Unit]\nStartLimitIntervalSec=0\n[Service]\nRestartSec=15\n'
        for key in HOME XDG_CONFIG_HOME XDG_STATE_HOME LANG PATH GUILDBOTICS_HUB_INSTANCE GUILDBOTICS_HOME GUILDBOTICS_CODE_HOST_DATA_DIR GUILDBOTICS_SERVER_PORT GUILDBOTICS_IDENTITY_ROOT GUILDBOTICS_HUB_STORAGE; do
            eval "value=\${$key:-}"
            unit_env "$key" "$value"
        done
        for name in guildbotics-device guildbotics-git; do
            printf 'LoadCredentialEncrypted=%s:%s/hub/%s.cred\n' "$name" "$(printf '%s' "$GUILDBOTICS_HOME" | sed 's/%/%%/g')" "$name"
        done
        # The ':' prefix turns off ExecStart variable expansion.
        printf 'ExecStart=:/usr/bin/env "%s" server ' "$(unit_escape "$current")"
        if [ "$1" = "$target" ]; then
            printf 'start\nRestart=on-failure\nTimeoutStopSec=%s\n' "$exit_timeout"
            output=$log
        else
            printf 'hub-auto-update --checkout "%s"\nRestart=always\n' "$(unit_escape "$repo")"
            output=$logs-update.log
        fi
        printf 'StandardOutput=append:%s\nStandardError=inherit\n' "$(printf '%s' "$output" | sed 's/%/%%/g')"
        printf '[Install]\nWantedBy=default.target\n'
    } >"$lock/unit" || return
    mv -f "$lock/unit" "$units/$1" &&
        systemctl --user daemon-reload &&
        systemctl --user enable --now "$1"
}
remove_unit() {
    if [ -f "$units/$1" ]; then
        systemctl --user disable --now "$1"
        rm -f "$units/$1"
        systemctl --user daemon-reload
    fi
}

plist_value() { plutil -extract "$1" raw -o - "$agent_file" 2>/dev/null; }
setting() {
    if [ "$os" = Windows ]; then
        value=$(sed -n "s/^$1=//p" "$agent_file") || return
        [ -n "$value" ] || return 1
        case "$1" in
            PATH) cygpath -up "$value" ;;
            GUILDBOTICS_HUB_STORAGE) cygpath -au "$value" ;;
            *) printf '%s\n' "$value" ;;
        esac
    elif [ "$os" = Linux ]; then unit_setting "$1"
    else plist_value "EnvironmentVariables.$1"; fi
}
# A disk that is not mounted stops the operation: creating its path would put
# the build on another disk, which the mounted disk would later hide.
require_storage() {
    [ -z "${GUILDBOTICS_HUB_STORAGE:-}" ] || [ -d "$GUILDBOTICS_HUB_STORAGE" ] ||
        fail "GUILDBOTICS_HUB_STORAGE ($GUILDBOTICS_HUB_STORAGE) is not available. Mount the disk and retry."
}
use_storage() {
    [ -n "${GUILDBOTICS_HUB_STORAGE:-}" ] || return 0
    storage=$GUILDBOTICS_HUB_STORAGE/Hub${instance:+-$instance}
    if [ "$os" = Windows ]; then
        # Never point cleanup at an unverified external directory.
        [ "$action" != uninstall ] || return 0
        require_storage
        win secure hub "$storage"
    fi
    sources=$storage/builds
    backups=$storage/backups
    scratch=$storage/update-files
}
write_task_settings() {
    {
        printf 'PATH=%s\n' "$(cygpath -mp "$PATH")"
        printf 'SH=%s\n' "$(native /usr/bin/sh.exe)"
        git_exe=$(command -v git)
        case "$git_exe" in *.exe) ;; *) git_exe=$git_exe.exe ;; esac
        printf 'GIT=%s\n' "$(native "$git_exe")"
        printf 'GUILDBOTICS_HUB_INSTANCE=%s\n' "$instance"
        printf 'GUILDBOTICS_HOME=%s\n' "$GUILDBOTICS_HOME"
        printf 'GUILDBOTICS_CODE_HOST_DATA_DIR=%s\n' "$GUILDBOTICS_CODE_HOST_DATA_DIR"
        printf 'GUILDBOTICS_SERVER_PORT=%s\n' "${GUILDBOTICS_SERVER_PORT:-}"
        printf 'GUILDBOTICS_IDENTITY_ROOT=%s\n' "${GUILDBOTICS_IDENTITY_ROOT:-}"
        printf 'GUILDBOTICS_HUB_STORAGE=%s\n' "$(native "${GUILDBOTICS_HUB_STORAGE:-}")"
    } >"$lock/task.env"
    mv -f "$lock/task.env" "$agent_file"
}
# A build is named by its revision directory; the executable reports that
# directory by its physical path, which need not spell $builds.
built_from() {
    tree=$("$1" server hub-probe --source) || return
    printf '%s/%s/guildbotics-bin%s\n' "$sources" "${tree##*/}" "$ext"
}
start_task() {
    tree=$(built_from "$current") || return
    mkdir -p "$hub/logs" &&
        cp "${tree%/*}/hub-supervisor.exe" "$lock/$1-task.exe" &&
        mv -f "$lock/$1-task.exe" "$hub/$1-task.exe" && win start "$1"
}
installed() {
    if [ "$os" = Windows ]; then
        [ -f "$agent_file" ] && grep -Fxq "GUILDBOTICS_HUB_INSTANCE=$instance" "$agent_file"
    elif [ "$os" = Linux ]; then
        grep -Fqx "ExecStart=:/usr/bin/env \"$(unit_escape "$current")\" server start" "$agent_file" 2>/dev/null
    else
        [ "$(plist_value ProgramArguments.0)" = "$current" ]
    fi
}
require_agent() {
    if installed; then
        if [ -x "$current" ]; then return 0; fi
        if [ "$os" = Windows ] && [ -f "$pending" ]; then
            [ "$action" = recover ] && return 0
            fail "An update has not finished. Run: $self recover"
        fi
    fi
    fail "The integrated $service is not installed. Run: $self install"
}
read_settings() {
    # Run commands against the same
    # machine root, code host data directory and port as the installed agent.
    agent_path=$(setting PATH)
    GUILDBOTICS_CODE_HOST_DATA_DIR=$(setting GUILDBOTICS_CODE_HOST_DATA_DIR) ||
        fail "The $service has no GUILDBOTICS_CODE_HOST_DATA_DIR."
    GUILDBOTICS_HOME=$(setting GUILDBOTICS_HOME)
    GUILDBOTICS_SERVER_PORT=$(setting GUILDBOTICS_SERVER_PORT || true)
    GUILDBOTICS_IDENTITY_ROOT=$(setting GUILDBOTICS_IDENTITY_ROOT || true)
    GUILDBOTICS_HUB_STORAGE=$(setting GUILDBOTICS_HUB_STORAGE || true)
    export GUILDBOTICS_CODE_HOST_DATA_DIR GUILDBOTICS_HOME GUILDBOTICS_SERVER_PORT GUILDBOTICS_IDENTITY_ROOT
    if [ "$os" = Windows ]; then
        export PATH="$agent_path" GUILDBOTICS_HUB_STORAGE
    elif [ "$os" = Linux ]; then
        LANG=$(unit_setting LANG)
        export LANG PATH="$agent_path" GUILDBOTICS_HUB_STORAGE
    fi
    use_storage
}
case "$action" in
    auto-install|auto-uninstall)
        auto_label=$label.update
        if [ "$os" != Darwin ]; then
            if [ "$action" = auto-uninstall ]; then
                if [ "$os" = Windows ]; then
                    win remove update
                    rm -f "$hub/update-task.exe"
                else remove_unit "$auto_label.service"; fi
                exit 0
            fi
            require_agent
            read_settings
        else
            auto_plist=$HOME/Library/LaunchAgents/$auto_label.plist
            auto_target=$domain/$auto_label
            if launchctl print "$auto_target" >/dev/null 2>&1; then
                launchctl bootout "$auto_target" || true
                auto_waited=0
                while launchctl print "$auto_target" >/dev/null 2>&1; do
                    [ "$auto_waited" -lt 30 ] || fail "The automatic update agent did not stop."
                    sleep 1
                    auto_waited=$((auto_waited + 1))
                done
            fi
            if [ "$action" = auto-uninstall ]; then rm -f "$auto_plist"; exit 0; fi
            # launchd runs the loop from the signed build, which names it to macOS.
            [ -x "$current" ] || fail "The integrated $service is not installed. Run: $self install"
        fi
        check_build_tools
        if [ "$os" = Windows ]; then
            win stop update
            start_task update
            exit 0
        elif [ "$os" = Linux ]; then
            loginctl enable-linger
            remove_unit "$auto_label.service"
            write_unit "$auto_label.service"
            exit 0
        fi
        mkdir -p "$(dirname "$auto_plist")" "$HOME/Library/Logs"
        auto_xml() { printf '%s' "$1" | sed 's/\&/\&amp;/g; s/</\&lt;/g; s/>/\&gt;/g'; }
        {
            printf '%s\n' '<?xml version="1.0" encoding="UTF-8"?>' '<plist version="1.0"><dict>'
            printf '<key>Label</key><string>%s</string>\n' "$auto_label"
            printf '<key>ProgramArguments</key><array><string>%s</string><string>server</string><string>hub-auto-update</string><string>--checkout</string><string>%s</string></array>\n' "$(auto_xml "$current")" "$(auto_xml "$repo")"
            printf '<key>WorkingDirectory</key><string>%s</string>\n' "$(auto_xml "$repo")"
            printf '<key>EnvironmentVariables</key><dict><key>PATH</key><string>%s</string><key>HOME</key><string>%s</string>' "$(auto_xml "$PATH")" "$(auto_xml "$HOME")"
            if [ -n "$instance" ]; then printf '<key>GUILDBOTICS_HUB_INSTANCE</key><string>%s</string>' "$instance"; fi
            printf '</dict>\n'
            printf '%s\n' '<key>RunAtLoad</key><true/>' '<key>KeepAlive</key><true/>' '<key>ThrottleInterval</key><integer>15</integer>'
            printf '<key>StandardOutPath</key><string>%s</string><key>StandardErrorPath</key><string>%s</string>\n' "$(auto_xml "$logs-update.log")" "$(auto_xml "$logs-update.log")"
            printf '%s\n' '</dict></plist>'
        } >"$auto_plist"
        plutil -lint "$auto_plist"
        launchctl enable "$domain/$auto_label"
        launchctl bootstrap "$domain" "$auto_plist"
        exit 0
        ;;
esac

if [ "$os" = Windows ]; then
    loaded() { win running; }
    unload() { win stop && rm -f "$hub/hub.pid" "$hub/start-failed"; }
    job_pid() { loaded && cat "$hub/hub.pid"; }
    bootstrap() { start_task hub; }
elif [ "$os" = Linux ]; then
    loaded() { systemctl --user is-active --quiet "$target"; }
    unload() {
        if [ -f "$agent_file" ]; then systemctl --user stop "$target"; fi
    }
    job_pid() { systemctl --user show --property=MainPID --value "$target"; }
    bootstrap() {
        exit_timeout=$("$current" server hub-probe --exit-timeout) && write_unit "$target"
    }
else
    loaded() { launchctl print "$target" >/dev/null 2>&1; }
    # launchctl bootout can return, or fail with "Operation now in progress",
    # while launchd still lists the job, and a bootstrap or install refuses a
    # listed job. Wait until it is gone, as long as launchd may take to stop it.
    unload() {
        loaded || return 0
        launchctl bootout "$target" || true
        limit=$(($(plist_value ExitTimeOut) + 30))
        waited=0
        while loaded; do
            if [ "$waited" -ge "$limit" ]; then
                printf 'launchd still lists %s after %s seconds.\n' "$label" "$limit" >&2
                return 1
            fi
            sleep 1
            waited=$((waited + 1))
        done
    }
    job_pid() { launchctl print "$target" 2>/dev/null | awk '$1 == "pid" && $2 == "=" { print $3; exit }'; }
    bootstrap() {
        write_plist && launchctl enable "$target" && launchctl bootstrap "$domain" "$agent_file"
    }
fi
assert_stopped() {
    holder=$("$1" server hub-probe) || return
    [ -z "$holder" ] || fail "A GuildBotics server is running (PID $holder). Stop it before continuing."
}
stop_agent() {
    holder=$("$current" server hub-probe) || return
    if [ -n "$holder" ]; then
        [ "$holder" = "$(job_pid)" ] ||
            fail "A GuildBotics server outside this $service is running (PID $holder)."
        # This script is newer than the build it stops: a request goes in the
        # environment, which a build without it ignores, never as an option.
        env -u GUILDBOTICS_HUB_STOP_REASON -u GUILDBOTICS_HUB_SERVICE_STATE -u GUILDBOTICS_HUB_STOP_INTERRUPT ${1:+"GUILDBOTICS_HUB_SERVICE_STATE=$1"} "GUILDBOTICS_HUB_STOP_REASON=${2:-stop}" ${3:+"GUILDBOTICS_HUB_STOP_INTERRUPT=$3"} "$current" server stop || return
    fi
    unload
}
agent_ready() {
    holder=$("$current" server hub-probe --ready) &&
        [ -n "$holder" ] && [ "$holder" = "$(job_pid)" ]
}
wait_ready() {
    # The proof is served after both servers are ready. Match the lock holder
    # to this job, and allow the owner time to answer macOS access dialogs.
    deadline=$(($(date +%s) + 1200))
    while [ "$(date +%s)" -lt "$deadline" ]; do
        if agent_ready; then return 0; fi
        if [ "$os" != Darwin ]; then
            if [ "$os" = Windows ] && [ -e "$hub/start-failed" ]; then return 1; fi
            loaded || return 1
            sleep 1
            continue
        fi
        job=$(launchctl print "$target") || return 1
        if printf '%s\n' "$job" | awk '
            $1 == "pid" && $2 == "=" { running = 1 }
            $1 == "last" && $2 == "exit" && $3 == "code" && $5 ~ /^[0-9]+$/ { exited = 1 }
            END { exit !(exited && !running) }
        '; then
            break
        fi
        sleep 1
    done
    return 1
}
start_agent() {
    if bootstrap && wait_ready || agent_ready; then return 0; fi
    printf 'The Hub did not start. See %s.\n' "$log" >&2
    return 1
}
point_current() {
    cp "$1" "$lock/current$ext" || return
    if [ "$os" = Windows ]; then win switch
    else mv -f "$lock/current" "$current"; fi
}
team_of() { codesign -dv "$1" 2>&1 | sed -n 's/^TeamIdentifier=//p'; }

verified_install=
build_head() {
    if [ "$os" = Darwin ]; then
        stage="checking the signing identity"
        # Match the whole SHA-1 or the whole quoted name of a valid identity.
        security find-identity -v -p codesigning |
            awk -v id="$identity" '$2 == id || index($0, "\"" id "\"") { found = 1 } END { exit !found }' ||
            fail "\"$identity\" is not a valid code signing identity in the Keychain."
    fi
    stage=build
    revision=$(git -C "$repo" rev-parse --verify HEAD)
    # A manual retry must use the release selected before the build started.
    record=$hub/release-tags/$revision
    if [ -z "${verified_install:-}" ] && [ -f "$record" ]; then
        GUILDBOTICS_HUB_RELEASE=$(cat "$record")
        export GUILDBOTICS_HUB_RELEASE
    elif [ -z "${verified_install:-}" ] && [ -f "$hub/hub-channel.json" ] && [ "$action" = update ]; then
        fail "No verified release for this checkout. Select an update on the Hub."
    fi
    source=$sources/$revision
    candidate=$source/guildbotics-bin$ext
    # A killed operation can leave its scratch files behind.
    rm -rf "$scratch"
    mkdir -p "$sources" "$scratch"
    if [ -x "$candidate" ]; then
        cp "$candidate" "$candidate.new"
    else
        # The binary uses templates and the Desktop build in its source tree.
        # Keep this exact source at its build path even as the Hub checkout advances.
        rm -rf "$source"
        mkdir "$source"
        git -C "$repo" archive --format=tar --output="$scratch/source.tar" "$revision"
        tar -xf "$scratch/source.tar" -C "$source"
        rm -f "$scratch/source.tar"
        (
            cd "$source"
            # Windows locks are mandatory. Leave go.mod writable.
            if [ "$os" = Windows ]; then : >.hub-source.lock; fi
            npm ci
            npm run build --workspace desktop
            # The archive is no repository: the version comes from its .build-commit.
            GOCACHE=$storage/go/build GOMODCACHE=$storage/go/mod \
                scripts/go-build.sh --embed-runtime -o "$candidate.new" ./go/cmd/guildbotics
        )
    fi
    if [ "$os" = Darwin ]; then
        # Sign a reused build too, so that every build carries the recorded identity.
        stage=signing
        # Every Hub runs the same program, so a copy keeps the Hub's signing identifier.
        codesign --force -s "$identity" -i local.guildbotics "$candidate.new"
        # Keychain access survives a rebuild only for a signer with a Team ID, and
        # only while that Team ID stays the same.
        team=$(team_of "$candidate.new")
        printf '%s\n' "$team" | grep -Eq '^[0-9A-Z]{10}$' ||
            fail "\"$identity\" has no Team ID, so macOS would ask for Keychain access after every update."
        [ "$team" = "${running_team-$team}" ] ||
            fail "\"$identity\" signs for Team ID $team, but the running build is signed for $running_team. To change teams, $(reinstall_hint)."
    fi
    mv -f "$candidate.new" "$candidate"
    "$candidate" server hub-build-info --checkout "$repo" --to "$source"
}
# BSD date lacks subsecond precision.
now_ms() {
    stamp=$(date +%s%3N 2>/dev/null || true)
    case "$stamp" in
        ""|*[!0-9]*) printf '%s000\n' "$(date +%s)" ;;
        *) printf '%s\n' "$stamp" ;;
    esac
}
backup_and_rehearse() {
    stage=backup
    mkdir -p "$backups"
    backup=$(mktemp -d "$backups/hub-update-$(date -u +%Y%m%dT%H%M%SZ).XXXXXX")
    # Older builds ignore the environment variable and copy the ZIPs.
    env GUILDBOTICS_HUB_LINK_CI_ARTIFACTS=1 "$current" server hub-data backup --to "$backup"
    printf 'Backup before update: %s\n' "$backup"

    # No other backup writer can run under operation. Remove interrupted copies.
    set --
    for saved in "$backups"/hub-update-*; do
        if [ "$saved" != "$backup" ] && [ -d "$saved" ] && [ ! -L "$saved" ]; then
            if [ -f "$saved/manifest.json" ]; then set -- "$@" "$saved"
            else rm -rf "$saved"; fi
        fi
    done
    while [ "$#" -gt 2 ]; do rm -rf "$1"; shift; done

    stage=rehearsal
    rehearsal=$scratch/rehearsal
    "$current" server hub-data restore --from "$backup" --data-dir "$rehearsal" --link-ci-artifacts
    "$candidate" server hub-data upgrade --data-dir "$rehearsal"
}

xml() { printf '%s' "$1" | sed 's/\&/\&amp;/g; s/</\&lt;/g; s/>/\&gt;/g'; }
entry() { printf '<key>%s</key><string>%s</string>\n' "$1" "$(xml "$2")"; }
write_plist() {
    exit_timeout=$("$current" server hub-probe --exit-timeout) || return
    mkdir -p "$(dirname "$agent_file")" "$(dirname "$log")" || return
    {
        printf '%s\n' '<?xml version="1.0" encoding="UTF-8"?>' '<plist version="1.0"><dict>'
        entry Label "$label"
        printf '<key>ProgramArguments</key><array><string>%s</string><string>server</string><string>start</string></array>\n' "$(xml "$current")"
        printf '%s\n' '<key>EnvironmentVariables</key><dict>'
        entry PATH "$agent_path"
        entry GUILDBOTICS_CODE_HOST_DATA_DIR "$GUILDBOTICS_CODE_HOST_DATA_DIR"
        entry GUILDBOTICS_HOME "$GUILDBOTICS_HOME"
        if [ -n "${GUILDBOTICS_IDENTITY_ROOT:-}" ]; then entry GUILDBOTICS_IDENTITY_ROOT "$GUILDBOTICS_IDENTITY_ROOT"; fi
        if [ -n "${GUILDBOTICS_HUB_STORAGE:-}" ]; then entry GUILDBOTICS_HUB_STORAGE "$GUILDBOTICS_HUB_STORAGE"; fi
        if [ -n "${GUILDBOTICS_SERVER_PORT:-}" ]; then entry GUILDBOTICS_SERVER_PORT "$GUILDBOTICS_SERVER_PORT"; fi
        printf '%s\n' '</dict>' \
            '<key>RunAtLoad</key><true/>' \
            '<key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>' \
            '<key>ThrottleInterval</key><integer>15</integer>' \
            "<key>ExitTimeOut</key><integer>$exit_timeout</integer>"
        entry StandardOutPath "$log"
        entry StandardErrorPath "$log"
        printf '%s\n' '</dict></plist>'
    } >"$lock/agent.plist" || return
    plutil -lint "$lock/agent.plist" >/dev/null || return
    mv -f "$lock/agent.plist" "$agent_file"
}
# Guidance runs with this Hub's settings, whatever the shell it is pasted into
# sets: a bare guildbotics may run another Hub's build against other data.
hub_env() {
    unset_settings= settings=
    for key in GUILDBOTICS_HOME GUILDBOTICS_CODE_HOST_DATA_DIR GUILDBOTICS_SERVER_PORT GUILDBOTICS_IDENTITY_ROOT GUILDBOTICS_HUB_STORAGE; do
        eval "value=\${$key:-}"
        if [ -n "$value" ]; then settings="$settings$key=$(quote "$value") "
        else unset_settings="$unset_settings-u $key "; fi
    done
    if [ -n "$instance" ]; then settings="${settings}GUILDBOTICS_HUB_INSTANCE=$instance "
    else unset_settings="$unset_settings-u GUILDBOTICS_HUB_INSTANCE "; fi
    printf 'env %s%s' "$unset_settings" "$settings"
}
cli_hint() { printf '%s%s' "$(hub_env)" "$(quote "$current")"; }
reinstall_hint() {
    printf 'run %s uninstall, then: GUILDBOTICS_HUB_SIGNING_IDENTITY=<identity> %s%s install' \
        "$self" "$(hub_env)" "$(quote "$repo/scripts/hub-server.sh")"
}
install_assets() {
    stage="installing the CLI and skill"
    if "$current" install; then return 0; fi
    printf 'The Hub is running. Retry CLI and skill installation with: %s install\n' "$(cli_hint)" >&2
    return 1
}
# Each build keeps a large source tree, which its executable reads at run time.
# Keep the running build, the candidate, and the installed CLI's build, which
# may start at any time; hub-prune also keeps every tree a process holds.
# A failed removal is retried by the next update.
remove_unused_builds() {
    running_tree=${previous%/*}
    candidate_tree=${candidate%/*}
    set -- --keep "${running_tree##*/}" --keep "${candidate_tree##*/}"
    if cli=$("$GUILDBOTICS_HOME/bin/guildbotics$ext" server hub-probe --source 2>/dev/null); then
        set -- "$@" --keep "${cli##*/}"
    fi
    "$candidate" server hub-prune "$@" "$sources" || :
}
upgrade_live() {
    GUILDBOTICS_HUB_UPGRADE_JOURNAL="$(native "$journal")" "$1" server hub-data upgrade
}
# Each pair names a private staging directory and the original sibling.
finish_files() {
    list=$journal
    if [ "$1" = commit ]; then
        list=$journal.committed
        if [ -f "$journal" ]; then mv "$journal" "$list" || return; fi
    fi
    [ -f "$list" ] || return 0
    while IFS= read -r dir; do
        IFS= read -r name || return 1
        if [ "$os" = Windows ]; then
            case "$dir" in [a-zA-Z]:[\\/]*|/*) ;; *) return 1 ;; esac
            case "$name" in *'\'*|*:*) return 1 ;; esac
            dir=$(cygpath -au "$dir") || return
        fi
        case "$dir" in /*/.hub-upgrade-*) ;; *) return 1 ;; esac
        case "$name" in ""|.|..|*/*) return 1 ;; esac
        if [ -f "$dir/old.tmp" ]; then
            if [ "$1" = rollback ] && ! [ "$dir/old.tmp" -ef "${dir%/*}/$name" ]; then
                mv -f "$dir/old.tmp" "${dir%/*}/$name" || return
            else
                rm -f "$dir/old.tmp" || return
            fi
        fi
        rm -f "$dir/new.tmp" || return
        if [ -d "$dir" ]; then rmdir "$dir" || return; fi
    done <"$list"
    if [ "$1" = rollback ]; then rm -f "$list"; fi
}
# A serving job may already have written new data. Retire any exchange
# journal with the recovery pair so a later rollback cannot replay it.
finish_switch() {
    finish_files commit || return
    rm -f "$pending" "$next" "$journal.committed"
}
complete_activation() {
    finish_switch || return
    # Activation is committed: cleanup must not block asset installation or
    # turn a successful update into a failure in the automatic update loop.
    activation_install_status=0
    install_assets || activation_install_status=$?
    if ! "$current" environment prune; then
        printf 'Snapshot cleanup deferred. After the environment build finishes, run: %s environment prune\n' "$(cli_hint)" >&2
    fi
    return "$activation_install_status"
}
keep_previous() {
    finish_switch || return
    printf 'The update was not applied. The previous build is running again. Run: %s update\n' "$self" >&2
}
confirm_previous() {
    # Use the candidate for this probe: the old CLI may predate --serving.
    holder=$("$next" server hub-probe --serving) &&
        [ -n "$holder" ] && [ "$holder" = "$(job_pid)" ] ||
        fail "Cannot confirm the previous Hub is still serving. Wait for shutdown to finish. Run: $self recover"
    keep_previous
}
rollback() {
    # The start failed before its authenticated readiness was observed.
    unload || return
    assert_stopped "$pending" || return
    finish_files rollback || return
    point_current "$pending" || return
    # The previous build may refuse the upgraded schema. Leave the data in
    # place and stay stopped for the operator to decide how to restore it.
    if ! "$current" server hub-data check; then
        if [ "$os" = Linux ]; then systemctl --user disable "$target" || return
        elif [ "$os" = Darwin ]; then launchctl disable "$target" || return; fi
        printf 'The previous build cannot check the live data. Backups: %s. Decide what to restore before restarting.\n' "$backups" >&2
        return 1
    fi
    start_agent && keep_previous
}

if [ "$action" != install ]; then
    require_agent
    read_settings
    # Uninstalling stays possible while the disk is away.
    [ "$action" = uninstall ] || require_storage
fi
if [ -e "$pending" ] && [ "$action" != recover ]; then
    fail "An update has not finished. Run: $self recover"
fi
case "$action" in
    install)
        agent_path=$PATH
        if [ "$os" = Windows ]; then
            : "${GUILDBOTICS_HOME:=$profile/.guildbotics}"
            windows_path() {
                case "$2" in
                    ''|/*|[A-Za-z]:[\\/]*) native "$2" ;;
                    *) fail "$1 must be an absolute path." ;;
                esac
            }
            [ -n "${GUILDBOTICS_CODE_HOST_DATA_DIR:-}" ] || fail "Set GUILDBOTICS_CODE_HOST_DATA_DIR to the absolute path of the code host's data."
            GUILDBOTICS_HOME=$(windows_path GUILDBOTICS_HOME "$GUILDBOTICS_HOME")
            GUILDBOTICS_CODE_HOST_DATA_DIR=$(windows_path GUILDBOTICS_CODE_HOST_DATA_DIR "${GUILDBOTICS_CODE_HOST_DATA_DIR:-}")
            GUILDBOTICS_IDENTITY_ROOT=$(windows_path GUILDBOTICS_IDENTITY_ROOT "${GUILDBOTICS_IDENTITY_ROOT:-}")
            GUILDBOTICS_HUB_STORAGE=$(windows_path GUILDBOTICS_HUB_STORAGE "${GUILDBOTICS_HUB_STORAGE:-}")
            if [ -n "$GUILDBOTICS_HUB_STORAGE" ]; then GUILDBOTICS_HUB_STORAGE=$(cygpath -au "$GUILDBOTICS_HUB_STORAGE"); fi
            export GUILDBOTICS_IDENTITY_ROOT GUILDBOTICS_HUB_STORAGE
        else
            : "${GUILDBOTICS_HOME:=$HOME/.guildbotics}"
            case "${GUILDBOTICS_CODE_HOST_DATA_DIR:-}" in
                /*) ;;
                *) fail "Set GUILDBOTICS_CODE_HOST_DATA_DIR to the absolute path of the code host's data." ;;
            esac
            case "$GUILDBOTICS_HOME" in /*) ;; *) fail "GUILDBOTICS_HOME must be an absolute path." ;; esac
        fi
        case "${GUILDBOTICS_HUB_STORAGE:-}" in ''|/*) ;; *) fail "GUILDBOTICS_HUB_STORAGE must be an absolute path." ;; esac
        identity=${GUILDBOTICS_HUB_SIGNING_IDENTITY:-}
        [ "$os" != Darwin ] || [ -n "$identity" ] ||
            fail "Set GUILDBOTICS_HUB_SIGNING_IDENTITY to the code signing identity."
        case "$HOME$PATH$GUILDBOTICS_HOME$GUILDBOTICS_CODE_HOST_DATA_DIR${GUILDBOTICS_IDENTITY_ROOT:-}${GUILDBOTICS_SERVER_PORT:-}${GUILDBOTICS_HUB_STORAGE:-}$identity" in
            *'
'*) fail "Paths and environment settings must not contain line breaks." ;;
        esac
        export GUILDBOTICS_CODE_HOST_DATA_DIR GUILDBOTICS_HOME
        if [ -n "${GUILDBOTICS_HUB_STORAGE:-}" ]; then
            require_storage
            # Record one spelling: backup rotation compares these paths as text.
            GUILDBOTICS_HUB_STORAGE=$(CDPATH='' cd -P -- "$GUILDBOTICS_HUB_STORAGE" && pwd -P)
            # Pruning and the lock's removal must not reach into it.
            state_root=$(CDPATH='' cd -P -- "$hub/.." && pwd -P)
            case "$GUILDBOTICS_HUB_STORAGE/" in
                "$state_root"/*) fail "GUILDBOTICS_HUB_STORAGE must be outside $state_root." ;;
            esac
        fi
        if [ -e "$agent_file" ] || loaded; then
            installed || fail "Remove the existing $label $service before installing the integrated server."
            [ "$(setting GUILDBOTICS_HUB_STORAGE || true)" = "${GUILDBOTICS_HUB_STORAGE:-}" ] ||
                fail "GUILDBOTICS_HUB_STORAGE differs from the installed Hub's. To change it, run: $self uninstall, then install."
        fi
        use_storage
        case "$(git -C "$repo" config --get remote.origin.url 2>/dev/null || true)" in
            https://github.com/GuildBotics/GuildBotics|https://github.com/GuildBotics/GuildBotics.git|git@github.com:GuildBotics/GuildBotics.git)
                if [ ! -e "$current" ]; then
                    GUILDBOTICS_HUB_RELEASE=${GUILDBOTICS_HUB_RELEASE:-$(git -C "$repo" tag --points-at HEAD --list 'stable/*' --sort=-version:refname | head -1)}
                    if [ -z "$GUILDBOTICS_HUB_RELEASE" ]; then
                        failure_hint="No stable release selected. Check out a stable/* tag and run install again."
                        exit 2
                    fi
                    export GUILDBOTICS_HUB_RELEASE
                    tag_ref=refs/tags/$GUILDBOTICS_HUB_RELEASE
                    [ "$(git -C "$repo" rev-parse HEAD)" = "$(git -C "$repo" ls-remote --refs https://github.com/GuildBotics/GuildBotics.git "$tag_ref" | cut -f1)" ] || fail "Release tag mismatch."
                    verified_install=1
                fi ;;
        esac
        build_head
        if installed && [ -e "$current" ] && [ "$(built_from "$current")" != "$candidate" ]; then
            fail "A different build is installed. Run: $self update"
        fi
        if [ -n "${GUILDBOTICS_HUB_RELEASE:-}" ]; then
            if [ -n "$verified_install" ]; then
                mkdir -p "$hub/release-tags"
                printf '%s' "$GUILDBOTICS_HUB_RELEASE" >"$lock/tag"
                mv "$lock/tag" "$record"
            fi
            if [ ! -e "$hub/hub-channel.json" ]; then
                printf '%s\n' '{"channel":"stable","paused":false,"until":""}' >"$lock/channel"
                mv "$lock/channel" "$hub/hub-channel.json"
            fi
        fi
        stage="checking the stopped server"
        assert_stopped "$candidate"
        if [ "$os" = Linux ]; then "$candidate" server hub-credentials; fi
        "$candidate" server hub-data check
        unload
        stage="installing the agent"
        if [ "$os" = Linux ]; then loginctl enable-linger; fi
        point_current "$candidate"
        if [ "$os" = Windows ]; then write_task_settings; fi
        if [ "$os" = Darwin ]; then
            printf '%s\n' "$identity" >"$signing"
            printf 'Allow Keychain access and Documents folder access if macOS asks.\n'
        fi
        if ! start_agent; then
            unload
            exit 1
        fi
        install_assets
        printf 'Installed %s. Its output goes to %s.\n' "$label" "$log"
        ;;
    update)
        rm -f "$journal.committed"
        preparation_start=$(now_ms)
        stage="checking the running server"
        agent_ready ||
            fail "Start the installed $service before updating. Run: $self restart"
        if [ "$os" = Darwin ]; then
            [ -f "$signing" ] ||
                fail "No signing identity is recorded: $(reinstall_hint)."
            identity=$(cat "$signing")
            running_team=$(team_of "$current")
        fi
        # Fetch releases explicitly: the commit may already have been fetched
        # on a previous poll, before its release tag was published.
        stage="fetching release tags"
        if [ ! -f "$hub/hub-channel.json" ] && [ -z "${GUILDBOTICS_HUB_RELEASE:-}" ] && git -C "$repo" remote get-url origin >/dev/null 2>&1; then
            git -C "$repo" fetch --no-tags origin \
                'refs/tags/release/*:refs/tags/release/*' \
                'refs/tags/preview/*:refs/tags/preview/*' \
                'refs/tags/stable/*:refs/tags/stable/*'
        fi
        build_head
        previous=$(built_from "$current")
        if [ "$candidate" = "$previous" ]; then
            printf 'The Hub already uses %s.\n' "$revision"
            install_assets
            exit 0
        fi
        remove_unused_builds
        # Before the switch: machines that joined update to this version after it.
        stage="building the clients for other machines"
        "$candidate" server hub-clients --previous "$(basename "${previous%/*}")"
        # Copy while the server still runs; current stays until the switch.
        cp "$current" "$lock/update-from$ext"
        backup_and_rehearse
        # Publish the recovery pair before the first stop can disable the service.
        cp "$candidate" "$next"
        stage="stopping the previous build"
        stop_start=$(now_ms)
        printf "Hub preparation: %s ms\n" "$((stop_start - preparation_start))"
        mv -f "$lock/update-from$ext" "$pending"
        if ! stop_agent "$(native "$hub/service-before")" update 1; then
            # Only withdraw the pair if the installed job is still serving.
            confirm_previous
            exit 1
        fi
        assert_stopped "$current"
        stage="activating the new build"
        if upgrade_live "$candidate" &&
            point_current "$candidate" && start_agent; then
            printf "Hub downtime: %s ms\n" "$(($(now_ms) - stop_start))"
            complete_activation
            printf 'Hub updated to %s.\n' "$revision"
        else
            rollback
            exit 1
        fi
        ;;
    restart)
        stage=restart
        stop_agent "" restart
        assert_stopped "$current"
        start_agent
        ;;
    recover)
        stage=recovery
        if [ ! -f "$pending" ]; then
            "$resumed" || fail "There is no interrupted update to recover."
            # An interrupted preparation may have left a partial candidate.
            rm -f "$next"
            printf 'Cleared the interrupted operation. No switch is pending. Run: %s update\n' "$self"
            exit 0
        fi
        # File.Move can be interrupted after retiring the mapped image.
        if [ "$os" = Windows ] && [ ! -e "$current" ]; then
            if [ -f "$journal.committed" ]; then point_current "$next"
            else point_current "$pending"; fi
        fi
        if agent_ready; then
            # A reboot can also bring the old job back before the switch.
            active=$(built_from "$current")
            previous=$(built_from "$pending")
            if [ "$active" = "$previous" ]; then confirm_previous
            else complete_activation; fi
        elif [ -f "$journal.committed" ]; then
            unload
            assert_stopped "$current"
            start_agent
            complete_activation
        elif [ -f "$journal" ]; then
            rollback
        else
            unload
            assert_stopped "$current"
            # Data the owner put back in the previous format fails the
            # check and returns to the previous build; checked data finishes
            # its conversion.
            if [ -x "$next" ] &&
                "$next" server hub-data check &&
                upgrade_live "$next" &&
                point_current "$next" && start_agent; then
                complete_activation
            else
                rollback
            fi
        fi
        ;;
    uninstall)
        stage=uninstall
        stop_agent
        if [ "$os" = Windows ]; then
            win remove
            rm -f "$agent_file" "$hub/hub-task.exe"
        elif [ "$os" = Linux ]; then remove_unit "$target"
        else rm -f "$agent_file"; fi
        ;;
esac
