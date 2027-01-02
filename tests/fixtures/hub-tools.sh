#!/bin/sh
set -eu
name=${0##*/}
{
    printf '%s' "$name"
    for arg do printf '|%s' "$arg"; done
    printf '\n'
} >>"$FAKE_ROOT/calls"
case "$name" in
    uname) cat "$FAKE_ROOT/os" ;;
    id) printf '1234\n' ;;
    npm|gcc) : ;;
    sleep) rm -f "$FAKE_ROOT/retrying" ;;
    cygpath)
        case "$2" in
            /usr/bin/sh.exe) echo /bin/sh ;;
            */git.exe) echo "${2%.exe}" ;;
            *) printf '%s\n' "$2" ;;
        esac ;;
    powershell.exe)
        shift 6
        op=$1 root=$2 role=$3
        case "$op" in
            preflight) [ ! -f "$FAKE_ROOT/no-hypervisor" ] ;;
            secure) mkdir -p "$root" ;;
            switch)
                if [ -e "$root/builds/current.exe" ]; then
                    mv "$root/builds/current.exe" "$root/builds/current.exe.old-$$"
                fi
                mv "$root/operation/current.exe" "$root/builds/current.exe" ;;
            start)
                [ -x "$root/$role-task.exe" ] || exit 2
                echo "$4" >"$FAKE_ROOT/task-$role"
                if [ "$role" = hub ]; then
                    build=$(sed -n 's/^# build: //p' "$root/builds/current.exe")
                    if [ "$build" != "$(cat "$FAKE_ROOT/fail-start" 2>/dev/null)" ]; then
                        echo 42 >"$root/hub.pid"
                        echo 42 >"$FAKE_ROOT/holder"
                    else
                        touch "$root/start-failed" "$FAKE_ROOT/retrying"
                    fi
                fi ;;
            running|status) [ -e "$root/hub.pid" ] || [ -e "$FAKE_ROOT/retrying" ] ;;
            stop) if [ "$role" = hub ]; then rm -f "$FAKE_ROOT/holder" "$FAKE_ROOT/retrying"; fi ;;
            remove) rm -f "$FAKE_ROOT/task-$role" ;;
            *) exit 2 ;;
        esac ;;
    # A test links these to record the call; the real tool still does the work.
    rm|tar)
        PATH=${PATH#*:}
        exec "$name" "$@"
        ;;
    node) printf 'v24.0.0\n' ;;
    go)
        case "$1" in
            # GOTOOLCHAIN=local go list -m: this Go builds go.mod.
            list) : ;;
            # go run ./go/cmd/msb-runtime: tests/scripts/test_go_build.py
            # covers the runtime install.
            run) : ;;
            env)
                case "$2" in
                    GOARCH) echo amd64 ;;
                    CGO_ENABLED) echo 1 ;;
                    CC) echo gcc ;;
                    GOOS) sed 's/^MINGW.*/Windows/' "$FAKE_ROOT/os" | tr '[:upper:]' '[:lower:]' ;;
                    *) exit 2 ;;
                esac ;;
            build)
                if [ -f "$FAKE_ROOT/start-during-build" ]; then touch "$FAKE_ROOT/service-running"; fi
                if [ -f "$FAKE_ROOT/stop-during-build" ]; then rm -f "$FAKE_ROOT/service-running"; fi
                if [ -f "$FAKE_ROOT/fail-build" ]; then
                    cat "$FAKE_ROOT/fail-build"
                    exit 1
                fi
                mkdir -p "$GOCACHE" "$GOMODCACHE"
                while [ "$1" != -o ]; do shift; done
                # A build is this stub marked with the commit's build-id and, like
                # scripts/go-build.sh, the path of its source tree.
                { cat "$0"; printf '# build: %s\n# source: %s\n' "$(cat build-id)" "$(pwd -P)"; } >"$2"
                chmod +x "$2"
                ;;
            *) exit 2 ;;
        esac
        ;;
    security) cat "$FAKE_ROOT/identities" ;;
    codesign)
        if [ "$1" = -dv ]; then
            # Like codesign, name no team for a file that is not signed at all.
            team=$(sed -n 's/^# team: //p' "$2")
            if [ -n "$team" ]; then printf 'TeamIdentifier=%s\n' "$team" >&2; fi
            exit 0
        fi
        [ ! -f "$FAKE_ROOT/fail-sign" ] || exit 1
        if [ -f "$FAKE_ROOT/no-team" ]; then team="not set"
        else team=$(cat "$FAKE_ROOT/team" 2>/dev/null || printf FIXTURE123); fi
        # A new signature replaces the previous one.
        { grep -v '^# \(signed\|team\): ' "$6"; printf '# signed: %s %s\n# team: %s\n' "$3" "$5" "$team"; } >"$6.signed"
        chmod +x "$6.signed"
        mv -f "$6.signed" "$6"
        ;;
    plutil)
        if [ "$1" = -lint ]; then exit 0; fi
        case "$2" in
            ProgramArguments.0) key=ProgramArguments ;;
            EnvironmentVariables.*) key=${2#*.} ;;
            ExitTimeOut)
                sed -n 's|^<key>ExitTimeOut</key><integer>\([0-9]*\)</integer>|\1|p' "$6" | grep . && exit 0
                exit 1
                ;;
            *) exit 2 ;;
        esac
        line=$(sed -n "s|^<key>$key</key>.*<string>\\([^<]*\\)</string>.*|\\1|p" "$6")
        if [ "$key" = ProgramArguments ]; then
            line=$(sed -n 's|^<key>ProgramArguments</key><array><string>\([^<]*\)</string>.*|\1|p' "$6")
        fi
        [ -n "$line" ] || exit 1
        printf '%s\n' "$line" | sed 's/&lt;/</g; s/&gt;/>/g; s/&amp;/\&/g'
        ;;
    loginctl) [ "$1" = enable-linger ] ;;
    systemctl)
        if [ "$1" = show ] && [ "$2" = --property=UnitFileState ] && [ "$3" = --value ]; then
            if [ -f "$FAKE_ROOT/$4" ]; then cat "$FAKE_ROOT/$4"
            else echo masked; fi
            exit 0
        fi
        [ "$1" = --user ] || exit 2
        case "$2" in
            is-active|status) [ -f "$FAKE_ROOT/job-pid" ] ;;
            show) cat "$FAKE_ROOT/job-pid" ;;
            daemon-reload|disable) : ;;
            stop) rm -f "$FAKE_ROOT/job-pid" "$FAKE_ROOT/holder" ;;
            enable)
                case "$4" in *.update.service) exit 0 ;; esac
                bin=$(sed -n 's/^ExecStart=:\/usr\/bin\/env "\(.*\)" server start$/\1/p' "$XDG_CONFIG_HOME/systemd/user/$4")
                build=$(sed -n 's/^# build: //p' "$bin")
                if [ "$build" != "$(cat "$FAKE_ROOT/fail-start" 2>/dev/null)" ]; then
                    echo 42 >"$FAKE_ROOT/job-pid"
                    echo 42 >"$FAKE_ROOT/holder"
                fi
                ;;
            *) exit 2 ;;
        esac
        ;;
    launchctl)
        case "$1" in
            print)
                case "$2" in */local.guildbotics*.update)
                    [ -f "$FAKE_ROOT/auto-loaded" ] || exit 1
                    if [ -f "$FAKE_ROOT/auto-unloading" ]; then rm -f "$FAKE_ROOT/auto-loaded" "$FAKE_ROOT/auto-unloading"; fi
                    exit 0 ;;
                esac
                # After a slow bootout, launchd lists the job for one more look.
                if [ -f "$FAKE_ROOT/unloading" ]; then
                    rm -f "$FAKE_ROOT/unloading"
                elif [ -f "$FAKE_ROOT/unloaded" ]; then
                    rm -f "$FAKE_ROOT/loaded" "$FAKE_ROOT/unloaded"
                fi
                [ -f "$FAKE_ROOT/loaded" ] || exit 1
                if [ -f "$FAKE_ROOT/job-pid" ]; then
                    printf '  pid = %s\n' "$(cat "$FAKE_ROOT/job-pid")"
                    printf '  last exit code = (never exited)\n'
                elif [ -f "$FAKE_ROOT/start-failed" ]; then
                    printf '  last exit code = 1\n'
                    if [ -f "$FAKE_ROOT/ready-after-exit" ]; then
                        printf '42\n' >"$FAKE_ROOT/job-pid"
                        printf '42\n' >"$FAKE_ROOT/holder"
                    fi
                fi
                ;;
            enable|disable) : ;;
            bootstrap)
                case "$3" in *local.guildbotics*.update.plist) exit 0 ;; esac
                # Like launchd, refuse a job that is still listed.
                if [ -f "$FAKE_ROOT/loaded" ]; then
                    printf 'Bootstrap failed: 5: Input/output error\n' >&2
                    exit 5
                fi
                touch "$FAKE_ROOT/loaded"
                bin=$(plutil -extract ProgramArguments.0 raw -o - "$3")
                build=$(sed -n 's/^# build: //p' "$bin")
                if [ "$build" = "$(cat "$FAKE_ROOT/fail-start" 2>/dev/null)" ]; then
                    touch "$FAKE_ROOT/start-failed"
                else
                    printf '42\n' >"$FAKE_ROOT/job-pid"
                    printf '42\n' >"$FAKE_ROOT/holder"
                    if [ -f "$FAKE_ROOT/service-autostart" ]; then touch "$FAKE_ROOT/service-running"; fi
                    if [ "$build" = new ] && [ -f "$FAKE_ROOT/unresponsive-after-update" ]; then touch "$FAKE_ROOT/unresponsive"; fi
                fi
                ;;
            bootout)
                case "$2" in */local.guildbotics*.update) touch "$FAKE_ROOT/auto-unloading"; exit 0 ;; esac
                if [ -f "$FAKE_ROOT/job-pid" ]; then rm -f "$FAKE_ROOT/holder"; fi
                rm -f "$FAKE_ROOT/job-pid" "$FAKE_ROOT/start-failed"
                if [ -f "$FAKE_ROOT/slow-bootout" ]; then
                    touch "$FAKE_ROOT/unloading" "$FAKE_ROOT/unloaded"
                    printf 'Boot-out failed: 36: Operation now in progress\n' >&2
                    exit 36
                else
                    rm -f "$FAKE_ROOT/loaded"
                fi
                ;;
            *) exit 2 ;;
        esac
        ;;
    current|guildbotics-bin|update-from|update-to|guildbotics|current.exe|guildbotics-bin.exe|update-from.exe|update-to.exe|guildbotics.exe)
        build=$(sed -n 's/^# build: //p' "$0")
        # The settings this program runs with, as pasted guidance gives them.
        printf 'home=%s code-host=%s identity=%s port=%s\n' "${GUILDBOTICS_HOME-unset}" \
            "${GUILDBOTICS_CODE_HOST_DATA_DIR-unset}" "${GUILDBOTICS_IDENTITY_ROOT-unset}" "${GUILDBOTICS_SERVER_PORT-unset}" \
            >"$FAKE_ROOT/settings"
        printf '%s' "$build" >>"$FAKE_ROOT/actions"
        for arg do printf '|%s' "$arg" >>"$FAKE_ROOT/actions"; done
        printf '\n' >>"$FAKE_ROOT/actions"
        pause() {
            if [ -f "$FAKE_ROOT/pause-$1" ]; then
                echo switching
                read -r resume
            fi
        }
        if [ "$*" = "server hub-data upgrade" ]; then pause upgrade; fi
        case "$1:${2:-}" in
            server:hub-build-info) exec "$GUILDBOTICS_TEST_BINARY" "$@" ;;
            server:hub-credentials) exec "$GUILDBOTICS_TEST_BINARY" "$@" ;;
            server:hub-phase) [ ! -f "$FAKE_ROOT/fail-hub-phase" ] ;;
            server:hub-data)
                case "$3" in
                    backup)
                        [ "$#" = 5 ] && [ "${GUILDBOTICS_HUB_LINK_CI_ARTIFACTS:-}" = 1 ] || exit 1
                        touch "$5/manifest.json" ;;
                    restore)
                        [ "$8" = --link-ci-artifacts ] && [ -z "${GUILDBOTICS_HUB_LINK_CI_ARTIFACTS:-}" ] || exit 1
                        [ -f "$5/manifest.json" ] || exit 1
                        mkdir "$7"
                        if [ -f "$FAKE_ROOT/steps" ]; then cp -R "$FAKE_ROOT/live/." "$7/"; fi
                        touch "$7/manifest.json" "$7/rehearsed"
                        ;;
                    upgrade|check)
                        if [ "$3" = upgrade ] && [ "$#" = 3 ] && [ "${0##*/}" = update-to ]; then
                            [ -n "${GUILDBOTICS_HUB_UPGRADE_JOURNAL:-}" ] || exit 1
                        fi
                        if [ "$3" = upgrade ] && [ -f "$FAKE_ROOT/steps" ]; then
                            dir=${5:-$FAKE_ROOT/live}
                            dir=$(cd "$dir" && pwd -P)
                            GB_TEST_ROLE=upgrade-fixture exec "$GUILDBOTICS_TEST_BINARY" server hub-data upgrade --data-dir "$dir" 2>>"$FAKE_ROOT/actions"
                        fi
                        if [ "$#" -gt 3 ]; then
                            # A restored backup: the rehearsal.
                            [ -f "$5/rehearsed" ] || exit 1
                            [ ! -f "$FAKE_ROOT/fail-rehearsal" ] || exit 1
                            [ ! -f "$FAKE_ROOT/fail-gb-rehearsal" ] || exit 1
                        else
                            [ ! -f "$FAKE_ROOT/holder" ] || exit 1
                            if [ "$3" = upgrade ] && [ -f "$FAKE_ROOT/change-schema" ]; then touch "$FAKE_ROOT/new-schema"; fi
                            if [ "$build" = old ]; then
                                [ ! -f "$FAKE_ROOT/gb-new-schema" ] || exit 1
                                [ "$3" != check ] || [ ! -f "$FAKE_ROOT/new-schema" ] || exit 1
                            else
                                # The new build reads only converted data.
                                if [ "$3" = check ] && [ -f "$FAKE_ROOT/change-schema" ] && [ ! -f "$FAKE_ROOT/new-schema" ]; then exit 1; fi
                                if [ "$3" = upgrade ] && [ -f "$FAKE_ROOT/change-gb-schema" ]; then touch "$FAKE_ROOT/gb-new-schema"; fi
                                [ ! -f "$FAKE_ROOT/fail-gb-live" ] || exit 1
                            fi
                        fi
                        ;;
                    *) exit 2 ;;
                esac
                ;;
            server:hub-clients)
                pause prepare
                [ ! -f "$FAKE_ROOT/fail-clients" ] || exit 1
                ;;
            server:hub-releases)
                [ ! -f "$FAKE_ROOT/fail-releases" ] || exit 1
                if [ -f "$FAKE_ROOT/releases" ]; then cat "$FAKE_ROOT/releases"; exit 0; fi
                since=$6
                found=false
                releases=
                for sha in $(git rev-list --first-parent FETCH_HEAD); do
                    if [ "$sha" = "$since" ]; then found=true; break; fi
                    releases="${releases}${releases:+,}{\"name\":\"release/$sha\",\"sha\":\"$sha\"}"
                done
                printf '{"since_on_main":%s,"releases":[%s]}\n' "$found" "$releases"
                ;;
            # The loop and the build removal under test are the real ones.
            server:hub-auto-update|server:hub-prune) exec "$GUILDBOTICS_TEST_BINARY" "$@" ;;
            server:hub-migration)
                if [ -n "${GB_TEST_RELEASES:-}" ]; then cat "$(sed -n 's/^# source: //p' "$0")/hub-update.json"; exit; fi
                printf '{"manual_update_version":0,"instructions":null}\n' ;;
            server:hub-notify)
                if [ -f "$FAKE_ROOT/fail-intent-save" ]; then
                    rmdir "$HOME/Library/Application Support/GuildBotics/Hub/auto-update.json.new" 2>/dev/null || :
                fi
                if [ -f "$FAKE_ROOT/block-go-intent-save" ]; then
                    rmdir "$HOME/Library/Application Support/GuildBotics/Hub/auto-update.json" 2>/dev/null || :
                fi
                if [ "${5:-}" = --asked ]; then asked=true; else asked=false; fi
                # The Hub refuses the notice, or ends before it answers.
                if [ -f "$FAKE_ROOT/fail-notify" ]; then
                    printf '{"sent":false,"stored":false,"asked":%s}\n' "$asked"
                    exit 1
                fi
                [ ! -f "$FAKE_ROOT/lose-notify" ] || exit 1
                printf '%s\n' "${GUILDBOTICS_IDENTITY_ROOT:-}" >"$FAKE_ROOT/notify-identity-root"
                stored=true
                if [ -f "$FAKE_ROOT/hub-stopped" ]; then
                    if [ -n "${5:-}" ]; then
                        printf '{"sent":false,"stored":false,"asked":%s}\n' "$asked"
                        exit 1
                    fi
                    stored=false
                fi
                if [ "${5:-}" = --sent ]; then into=stored-notices; else into=notifications; fi
                cat >>"$FAKE_ROOT/$into"
                printf '\n' >>"$FAKE_ROOT/$into"
                printf '{"sent":true,"stored":%s}\n' "$stored"
                ;;
            service:status)
                [ ! -f "$FAKE_ROOT/service-error" ] || exit 1
                if [ -f "$FAKE_ROOT/unresponsive" ]; then
                    printf '{"server_running":false,"running":false,"state":"stopped"}\n'
                    exit 0
                fi
                if [ -f "$FAKE_ROOT/service-running" ]; then active=true; else active=false; fi
                printf '{"server_running":true,"running":%s}\n' "$active"
                ;;
            service:start) touch "$FAKE_ROOT/service-running" ;;
            service:stop) rm -f "$FAKE_ROOT/service-running" ;;
            environment:prune)
                case "$*" in
                    *--workspace*)
                        if [ -f "$FAKE_ROOT/block-cleanup-unlock" ]; then
                            touch "$HOME/Library/Application Support/GuildBotics/Hub/operation/held"
                        fi ;;
                esac
                [ ! -f "$HOME/Library/Application Support/GuildBotics/Hub${GUILDBOTICS_HUB_INSTANCE:+-$GUILDBOTICS_HUB_INSTANCE}/builds/update-from" ] || exit 1
                [ ! -f "$FAKE_ROOT/fail-prune" ] || exit 1
                rm -rf "$FAKE_ROOT/obsolete-snapshot"
                ;;
            workspace:current)
                [ ! -f "$FAKE_ROOT/fail-workspace" ] || exit 1
                if [ -f "$FAKE_ROOT/fail-intent-save" ]; then
                    mkdir "$HOME/Library/Application Support/GuildBotics/Hub/auto-update.json.new"
                fi
                if [ -f "$FAKE_ROOT/block-go-intent-save" ]; then
                    mkdir "$HOME/Library/Application Support/GuildBotics/Hub/auto-update.json"
                fi
                printf '{"workspace":"%s/workspace"}\n' "$FAKE_ROOT"
                ;;
            environment:status)
                case "$*" in
                    *--workspace*) [ ! -f "$FAKE_ROOT/fail-status" ] || exit 1 ;;
                esac
                if [ -f "$FAKE_ROOT/environment" ]; then cat "$FAKE_ROOT/environment"
                else printf '{"image":{"reference":null},"snapshot":{"state":"ready"}}\n'; fi
                ;;
            server:hub-probe)
                if [ "${3:-}" = --serving ] && [ -f "$FAKE_ROOT/draining" ]; then exit 1; fi
                if [ "${3:-}" = --source ]; then
                    sed -n 's/^# source: //p' "$0"
                    exit 0
                fi
                if [ "${3:-}" = --exit-timeout ]; then
                    if [ "$build" = new ]; then printf '92\n'; else printf '91\n'; fi
                    exit 0
                fi
                if [ -f "$FAKE_ROOT/holder" ]; then cat "$FAKE_ROOT/holder"
                elif [ "$#" -eq 3 ]; then exit 1
                fi
                ;;
            server:stop)
                printf '%s\n' "${GUILDBOTICS_HUB_STOP_REASON:-}" >>"$FAKE_ROOT/stop-reasons"
                printf '%s\n' "${GUILDBOTICS_HUB_STOP_INTERRUPT-unset}" >>"$FAKE_ROOT/stop-interrupts"
                # Like clap, refuse an option: the build being stopped may predate any.
                [ "$#" -eq 2 ] || exit 2
                pause before-stop
                [ ! -f "$FAKE_ROOT/fail-stop" ] || exit 1
                # A build from before the request ignores it.
                if [ -n "${GUILDBOTICS_HUB_SERVICE_STATE:-}" ] && [ ! -f "$FAKE_ROOT/no-service-state" ]; then
                    if [ -f "$FAKE_ROOT/service-running" ]; then active=true; else active=false; fi
                    printf '{"service_running":%s}\n' "$active" >"$GUILDBOTICS_HUB_SERVICE_STATE"
                fi
                rm -f "$FAKE_ROOT/holder" "$FAKE_ROOT/job-pid" "$FAKE_ROOT/service-running"
                pause stop
                ;;
            install:)
                [ "$build" = old ] || [ ! -f "$FAKE_ROOT/fail-install" ] || exit 1
                # Like guildbotics install, copy this executable to the machine root.
                mkdir -p "$GUILDBOTICS_HOME/bin"
                cp "$0" "$GUILDBOTICS_HOME/bin/guildbotics"
                ;;
            *) exit 2 ;;
        esac
        ;;
    *) exit 2 ;;
esac
