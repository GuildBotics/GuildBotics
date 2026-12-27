#!/bin/sh
set -eu
umask 077
fail() { printf '%s\n' "$*" >&2; exit 1; }
action=${1:-help}
[ "$#" -eq 0 ] || shift
case "$action" in
    join|leave|status) ;;
    -h|--help|help) echo 'hub-forward.sh join --hub HOST [--port PORT] [--backup-dir PATH --keep-light N --keep-full N] | leave | status'; exit 0 ;;
    *) fail 'Use join, leave or status.' ;;
esac
hub= port=7878
export GB_BACKUP_DIR= GB_KEEP_LIGHT=24 GB_KEEP_FULL=7
while [ "$#" -gt 0 ]; do
    [ "$#" -ge 2 ] || fail 'Missing option value.'
    case "$1" in
        --hub) hub=$2 ;;
        --backup-dir) GB_BACKUP_DIR=$2 ;;
        --keep-light) GB_KEEP_LIGHT=$2 ;;
        --keep-full) GB_KEEP_FULL=$2 ;;
        --port) port=$2 ;;
        *) fail "Unknown option: $1" ;;
    esac
    shift 2
done
state=$HOME/.hub-forward
root=${GUILDBOTICS_HOME:-$HOME/.guildbotics}
key=$state/identity
known=$state/hosts
if [ "$action" != join ] && [ -f "$state/port" ]; then port=$(cat "$state/port"); hub=$(cat "$state/hub"); fi
case "$port" in ''|0*|*[!0-9]*) fail 'Invalid port.';; esac
[ "${#port}" -le 5 ] && [ "$port" -le 65535 ] || fail 'Invalid port.'
export GUILDBOTICS_SERVER_PORT=$port
os=$(uname -s)
case "$os" in Darwin|Linux) ;; *) fail 'Use macOS or Linux.';; esac
ssh_path=$(command -v ssh || :)
case "$hub" in -*|*[!a-zA-Z0-9_.:-]*) fail 'Use a hostname or IP address.';; esac
dest=gbf$port@$hub
name=hub-forward
diagnose() {
    if grep -qi 'Permission denied' "$1" 2>/dev/null; then
        echo 'Key refused. Check Settings > Machines. If disconnected, run leave before join.' >&2
    else echo 'Hub unreachable. Check the connection and host fingerprint.' >&2; fi
}
if [ "$action" = join ]; then
    [ -n "$hub" ] && [ -n "$ssh_path" ] || fail 'Provide --hub and install OpenSSH.'
    case "$HOME" in *'
'*) fail 'Invalid home path.';; esac
    mkdir -p "$state"
    if [ -f "$state/hub" ] && { [ "$(cat "$state/hub")" != "$hub" ] || [ "$(cat "$state/port")" != "$port" ]; }; then fail 'Run leave before switching Hubs.'; fi
    if [ ! -f "$key" ]; then ssh-keygen -q -t ed25519 -N '' -f "$key"; fi
    printf '%s\n' "$hub" >"$state/hub"
    printf '%s\n' "$port" >"$state/port"
    machine=$(hostname -s)
    case "$machine" in ''|*[!a-zA-Z0-9._-]*) fail 'Invalid machine name.';; esac
    printf '%s\n' "$machine"
    tmp=$(mktemp -d "$state/join.XXXXXXXX")
    trap 'rm -rf "$tmp"' EXIT
    # A new private hosts file forces explicit confirmation even after a restore.
    grant=$("$ssh_path" -F /dev/null -T -i "$key" -o IdentitiesOnly=yes -o IdentityAgent=none -o HostKeyAlgorithms=ssh-ed25519 -o StrictHostKeyChecking=ask -o GlobalKnownHostsFile=/dev/null -o "UserKnownHostsFile=\"$tmp/hosts\"" -o ConnectTimeout=10 -- "$dest" "join $machine" 2>"$state/error" |
        {
            IFS= read -r code || exit 1
            printf 'Approval: %s\n' "$code" >&2
            # EOF after the approval code means no grant was issued.
            if IFS= read -r answer; then printf %s "$answer"; fi
        }) ||
        {
            cat "$state/error" >&2
            # sshd drops a connection still unauthenticated after its login grace time;
            # one refused before the host key (kex_exchange_identification) is not that.
            if ! grep -qiE 'Permission denied|kex_exchange_identification' "$state/error" &&
                grep -qiE 'Broken pipe|Connection (closed|reset) by' "$state/error"; then
                echo 'The Hub closed the connection, as it does when the host fingerprint prompt waits too long. Run join again and answer the prompt promptly.' >&2
            else diagnose "$state/error"; fi
            exit 1
        }
    case "$grant" in *[!a-zA-Z0-9_-]*) fail 'Invalid approval.';; esac
    [ "${#grant}" = 43 ] || fail 'Approval expired or refused. Run join again.'
    mv "$tmp/hosts" "$known"
fi
log=$state/error
if [ "$os" = Darwin ]; then
    log=$root/hub-forward.log
    domain=gui/$(id -u)
    target=$domain/local.$name
    file=$HOME/Library/LaunchAgents/local.$name.plist
else
    file=${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user/$name.service
fi
if [ "$action" = status ]; then
    code=0
    if [ "$os" = Darwin ]; then
        detail=$(launchctl print "$target") || code=$?
    else
        detail=$(systemctl --user status "$name.service") || code=$?
    fi
    printf '%s\n' "$detail"
    # The error file describes the last ssh run; a running ssh supersedes it.
    case "$detail" in
        *'state = running'*|*'Active: active (running)'*) echo 'Forwarding is running.' ;;
        *) if [ -s "$log" ]; then diagnose "$log"; fi ;;
    esac
    exit "$code"
fi
if [ "$os" = Darwin ]; then
    # Do not suppress an actual failure to stop a loaded job.
    if launchctl print "$target" >/dev/null 2>&1; then
        launchctl bootout "$target"
    fi
fi
if [ "$action" = leave ]; then
    if [ -f "$key" ] && [ -n "$hub" ]; then
        ssh -F /dev/null -T -i "$key" -o IdentityAgent=none -o IdentitiesOnly=yes -o BatchMode=yes -o StrictHostKeyChecking=yes -o "UserKnownHostsFile=\"$known\"" -o ConnectTimeout=5 -- "$dest" leave || echo 'Check that the machine is disconnected on the Hub.' >&2
    fi
    if [ "$os" = Linux ] && [ -f "$file" ]; then systemctl --user disable --now "$name.service"; fi
    rm -f "$file"
    if [ "$os" = Linux ]; then systemctl --user daemon-reload; fi
    if [ -f "$state/hub" ] && [ ! -L "$root/bin" ]; then
        if [ -x "$root/bin/guildbotics" ]; then
            "$root/bin/guildbotics" leave
            rm -f "$root/bin/guildbotics"
        elif [ "$os" = Darwin ]; then
            # An interrupted install can leave a record without a runnable CLI.
            rm -f "$root/bin/guildbotics.signing"
        fi
    fi
    rm -rf "$state"
    exit 0
fi
set -- "$ssh_path" -F /dev/null -i "$key" -o IdentitiesOnly=yes -o IdentityAgent=none -o "UserKnownHostsFile=\"$known\"" -o GlobalKnownHostsFile=/dev/null -N -T -o ExitOnForwardFailure=yes -o ServerAliveInterval=15 -o ServerAliveCountMax=3 -o BatchMode=yes -o StrictHostKeyChecking=yes -L "127.0.0.1:$port:127.0.0.1:$port" -- "$dest"
mkdir -p "$(dirname "$file")"
temp=$(mktemp "$file.XXXXXX")
trap 'rm -f "$temp"; rm -rf "$tmp"' EXIT
if [ "$os" = Darwin ]; then
    xml() { printf '%s' "$1" | sed 's/\&/\&amp;/g; s/</\&lt;/g; s/>/\&gt;/g; s/"/\&quot;/g; s/'"'"'/\&apos;/g'; }
    {
        printf '%s\n' '<?xml version="1.0" encoding="UTF-8"?>' '<plist version="1.0"><dict>'
        printf '<key>Label</key><string>local.%s</string>\n' "$name"
        printf '%s\n' '<key>ProgramArguments</key><array>'
        # launchd appends to StandardErrorPath; keep only the current ssh run.
        for arg in /bin/sh -c 'umask 077; f=$1; shift; exec "$@" 2>"$f"' sh "$log" "$@"; do
            printf '<string>%s</string>\n' "$(xml "$arg")"
        done
        printf '%s\n' '</array>' '<key>RunAtLoad</key><true/>' '<key>KeepAlive</key><true/>' \
            '<key>ThrottleInterval</key><integer>15</integer>'
        printf '%s\n' '</dict></plist>'
    } >"$temp"
    mkdir -p "$root"
    mv -f "$temp" "$file"
    launchctl enable "$target"
    launchctl bootstrap "$domain" "$file"
else
    # systemd parses its own words, specifiers (%) and environment references ($).
    unit_word() { printf '%s' "$1" | sed 's/\\/\\\\/g; s/"/\\"/g; s/%/%%/g; s/\$/$$/g'; }
    {
        printf '%s\n' '[Unit]' 'Description=SSH loopback port forwarding' 'StartLimitIntervalSec=0' \
            '[Service]' 'Type=simple' 'Restart=always' 'RestartSec=15'
        printf 'StandardError=truncate:%s/error\n' "$(unit_word "$state")"
        # systemd forbids dollar signs in the executable word, even quoted.
        # env execs ssh, so the service still tracks the SSH process itself.
        printf 'ExecStart=/usr/bin/env '
        for arg do printf '"%s" ' "$(unit_word "$arg")"; done
        printf '\n%s\n' '[Install]' 'WantedBy=default.target'
    } >"$temp"
    mv -f "$temp" "$file"
    systemctl --user daemon-reload
    systemctl --user enable "$name.service"
    systemctl --user restart "$name.service"
fi
case "$os/$(uname -m)" in
    Darwin/arm64) target=aarch64-apple-darwin ;;
    Linux/x86_64) target=x86_64-unknown-linux-gnu ;;
    *) fail 'No client for this architecture.' ;;
esac
# curl reports every failed attempt; only the last one is a failure.
printf 'X-GuildBotics-Join: %s\n' "$grant" | curl -q --noproxy '*' -fsS --retry 8 --retry-connrefused --retry-delay 1 -H @- "http://127.0.0.1:$port/-/guildbotics/api/clients/$target/binary" -o "$tmp/guildbotics" 2>"$tmp/curl" ||
    { tail -n 1 "$tmp/curl" >&2; exit 1; }
chmod 700 "$tmp/guildbotics"
printf '%s\n' "$grant" | "$tmp/guildbotics" enroll
# The machine has joined, whatever comes of this, Ctrl+C too. It asks only in a
# terminal.
trap : INT
"$root/bin/guildbotics" environment login claude --local --offer || :
