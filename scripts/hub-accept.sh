#!/bin/sh
# Invoked by hub-server.sh. sshd never evaluates a remote command as shell text.
set -eu
umask 022
port=${GUILDBOTICS_SERVER_PORT:-7878}
case "$port" in ''|0*|*[!0-9]*) exit 2;; esac
[ "${#port}" -le 5 ] && [ "$port" -le 65535 ] || exit 2
os=$(uname -s)
case "$os" in Darwin|Linux) ;; *) exit 2;; esac
user=gbf$port
dir=/etc/guildbotics-forward/$port
conf=/etc/ssh/sshd_config.d/00-guildbotics-$port.conf
bridge=$((1024 + (port + 32000) % 64512))
keys_helper() {
    cat <<'KEYS'
#!/bin/sh
set -eu
port=${0%/*}
port=${port##*/}
bridge=$((1024 + (port + 32000) % 64512))
case "$1" in ''|*[!A-Za-z0-9+/]*) exit 1;; esac
answer=$(printf %s "$1" | /usr/bin/curl -q -fsS --noproxy '*' --max-time 3 -H 'X-GuildBotics-SSH: 1' --data-binary @- "http://127.0.0.1:$bridge/keys") || exit 1
suffix="command=\"/etc/guildbotics-forward/$port/apply $1\" ssh-ed25519 $1"
approval=${answer##* }
case "$answer" in
    "restrict,$suffix") printf '%s\n' "$answer";;
    "restrict,port-forwarding,permitopen=\"127.0.0.1:$port\",$suffix $approval")
        case "$approval" in *[!0-9a-f]*) exit 1;; esac
        [ "${#approval}" = 64 ] || exit 1
        # AuthorizedKeysCommand runs under this connection's privileged
        # monitor. Only its post-auth child runs as the forwarding user.
        monitor=$PPID
        started=$(ps -p "$monitor" -o lstart=) || exit 1
        same_monitor() {
            current=$(ps -p "$monitor" -o lstart=) && [ "$started" = "$current" ]
        }
        (
            trap '' HUP
            while same_monitor; do
                reply=$(printf '%s %s' "$1" "$approval" | /usr/bin/curl -q -fsS --noproxy '*' --max-time 35 -H 'X-GuildBotics-SSH: 1' --data-binary @- "http://127.0.0.1:$bridge/watch") || break
                [ "$reply" = 'active
renew' ] || break
            done
            # Let a concurrent join receive its grant. If revocation raced
            # authentication, wait for the unprivileged child to appear.
            while same_monitor; do
                sleep 1
                same_monitor || break
                # macOS sshd renames its session process to "sshd-session: <user>".
                pkill -P "$monitor" -u "gbf$port" '^sshd(-session)?(:|$)' && break
            done
        ) </dev/null >/dev/null 2>&1 &
        printf '%s\n' "${answer% *}";;
esac
KEYS
}
apply_helper() {
    cat <<'APPLY'
#!/bin/sh
set -eu
[ "$#" = 2 ] && [ "$1" = -c ] || exit 1
key=${2#"$0 "}
case "$key" in ''|*[!A-Za-z0-9+/]*) exit 1;; esac
[ "${#key}" = 68 ] || exit 1
port=${0%/*}
port=${port##*/}
bridge=$((1024 + (port + 32000) % 64512))
case "${SSH_ORIGINAL_COMMAND:-}" in leave|"join "*) ;; *) exit 1;; esac
[ "${#SSH_ORIGINAL_COMMAND}" -le 133 ] || exit 1
printf '%s %s' "$key" "$SSH_ORIGINAL_COMMAND" | /usr/bin/curl -q -NfsS --noproxy '*' --max-time 310 -H 'X-GuildBotics-SSH: 1' --data-binary @- "http://127.0.0.1:$bridge/apply"
APPLY
}
conf_text() {
    cat <<CONF
Match User $user
    AuthorizedKeysFile none
    AuthorizedKeysCommand $dir/keys %k
    AuthorizedKeysCommandUser $user
    AuthenticationMethods publickey
    PubkeyAuthentication yes
    PasswordAuthentication no
    KbdInteractiveAuthentication no
    AllowTcpForwarding local
    PermitOpen 127.0.0.1:$port
    AllowStreamLocalForwarding no
    PermitTTY no
    PermitUserRC no
    AllowAgentForwarding no
    X11Forwarding no
    PermitTunnel no
Match all
CONF
}
# The trailing dot keeps final newlines in the comparison.
same() { [ "$("$1"; echo .)" = "$(cat "$2" 2>/dev/null; echo .)" ]; }
# Readiness compares the installed files with this version's, so a file
# restored from another version is rewritten by the next forward-setup.
check() {
    for helper in keys apply; do
        [ -x "$dir/$helper" ] && same "${helper}_helper" "$dir/$helper" || return 1
    done
    same conf_text "$conf" && id "$user" >/dev/null 2>&1 || return 1
    if [ "$os" = Linux ]; then
        [ -d /var/empty ] && [ "$(systemctl is-enabled "user@$(id -u "$user").service" 2>/dev/null)" = masked ] || return 1
    fi
    settings=$(sshd -T -C "user=$user,host=localhost,addr=127.0.0.1") || return 1
    for setting in "authorizedkeysfile none" "authorizedkeyscommand $dir/keys %k" "authorizedkeyscommanduser $user" "authenticationmethods publickey" "passwordauthentication no" "kbdinteractiveauthentication no" "allowtcpforwarding local" "allowstreamlocalforwarding no" "permitopen 127.0.0.1:$port"; do
        printf '%s\n' "$settings" | grep -Fxiq "$setting" || return 1
    done
}
if check; then echo "Ready: $user"; exit 0; fi
[ "$1" = forward-setup ] || { echo "Not ready: $user" >&2; exit 1; }
[ "$(id -u)" = 0 ] || exit 1
if id "$user" >/dev/null 2>&1; then
    [ -f "$dir/managed" ] || { echo "Account already exists: $user" >&2; exit 1; }
fi
mkdir -p "$dir" /etc/ssh/sshd_config.d
chown root "$dir"
chmod 755 "$dir"
# sshd may run a helper at any time: replace each one whole.
for helper in keys apply; do
    "${helper}_helper" >"$dir/.$helper.new"
    chmod 755 "$dir/.$helper.new"
    mv -f "$dir/.$helper.new" "$dir/$helper"
done
if ! id "$user" >/dev/null 2>&1; then
    if [ "$os" = Darwin ]; then
        uid=$(dscl . -list /Users UniqueID | awk 'BEGIN { n=400 } { used[$2]=1 } END { while (used[n]) n++; if (n>=500) exit 1; print n }')
        dscl . -create "/Users/$user"
        dscl . -create "/Users/$user" UniqueID "$uid"
        dscl . -create "/Users/$user" PrimaryGroupID -2
        dscl . -create "/Users/$user" NFSHomeDirectory /var/empty
        dscl . -create "/Users/$user" UserShell "$dir/apply"
        dscl . -create "/Users/$user" IsHidden 1
        if dscl . -read /Groups/com.apple.access_ssh >/dev/null 2>&1; then
            dseditgroup -o edit -a "$user" -t user com.apple.access_ssh
        fi
    else
        useradd --system --user-group --no-create-home --home-dir /var/empty --shell "$dir/apply" "$user"
    fi
    touch "$dir/managed"
fi
if [ "$os" = Linux ]; then
    # sshd enters the home directory, and logind would start a service
    # manager with the desktop's user services for each forwarding login.
    mkdir -p /var/empty
    uid=$(id -u "$user")
    systemctl mask "user@$uid.service" >/dev/null
fi
conf_text >"$conf"
if ! sshd -t || ! check; then rm -f "$conf"; exit 1; fi
if [ "$os" = Darwin ]; then launchctl kickstart -k system/com.openssh.sshd
else systemctl reload sshd || systemctl reload ssh; fi
