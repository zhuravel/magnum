# shellcheck shell=bash disable=SC2034
# common.sh: what the scripts here share; they source it.
#
# magnum works on one machine, the server, and a run works on another: the Mac, with its checkout and its run log. No
# daemon is installed on the Mac, and its own registry is from before the move, so every script that needs a daemon or
# its data asks here first.

improve=${MAGNUM_IMPROVE_DIR:-$HOME/.local/share/magnum/improve}
mirror=$improve/server # server-evidence.sh's copy of the server's registries, reports and logs
ssh_opts=(-o BatchMode=yes -o ConnectTimeout=15 -o ServerAliveInterval=15 -o ServerAliveCountMax=4)

# daemon_here reports whether magnum's review daemon is installed on this machine: its LaunchAgent on macOS, its systemd
# unit elsewhere ($MAGNUM_REVIEW_UNIT where the config's [daemon] systemd_unit names another).
daemon_here() {
    case $(uname -s) in
    Darwin) [[ -f $HOME/Library/LaunchAgents/zhuravel.magnum.plist ]] ;;
    *) systemctl cat "${MAGNUM_REVIEW_UNIT:-magnum-review.service}" >/dev/null 2>&1 ;;
    esac
}

# server_host sets $host, the server's SSH host: $MAGNUM_SERVER, else the one line of $improve/server-host. It fails,
# with why in $host_why, when there is none.
server_host() {
    host=${MAGNUM_SERVER:-}
    if [[ -z $host && -f $improve/server-host ]]; then
        read -r host <"$improve/server-host" || true
    fi
    host_why=
    if [[ -z $host ]]; then
        host_why="no server is named: write its SSH host into $improve/server-host"
    elif [[ ! $host =~ ^[A-Za-z0-9][A-Za-z0-9._@-]*$ ]]; then
        host_why="the server's name in $improve/server-host or MAGNUM_SERVER is no SSH host"
    fi
    [[ -z $host_why ]]
}

# remote <arg>...: runs the script on stdin on $host, with these arguments.
remote() {
    local line="bash -s --" a
    for a in "$@"; do line+=" $(printf '%q' "$a")"; done
    ssh "${ssh_opts[@]}" "$host" "$line"
}

# plain reports whether a name is one word to every shell it passes: macOS's rsync hands the path of the other machine to
# the shell there as it is.
plain() { [[ $1 =~ ^[A-Za-z0-9/:._-]+$ && $1 != -* ]]; }

# copy <rsync args>...: rsync over the same connection. The path of the other machine must be plain. It tries three times,
# $COPY_PAUSE seconds apart (default 20): a network that drops for a moment ends no run, and a copy done twice is one.
copy() {
    local try
    for try in 1 2 3; do
        rsync -az -e "ssh ${ssh_opts[*]}" "$@" && return 0
        ((try == 3)) || sleep "${COPY_PAUSE:-20}"
    done
    return 1
}
