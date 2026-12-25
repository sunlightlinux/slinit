# shellcheck shell=dash disable=SC1090,SC2048,SC2139
# Runs one action of an OpenRC init script (#!/sbin/openrc-run) without
# OpenRC: sh -c THIS openrc-run ACTION SCRIPT NAME RC.CONF CONF.D
#
# The script is sourced, after rc.conf and its conf.d files, into a shell
# that has what openrc-run gives it: the default start, stop and status,
# the _pre and _post functions, and the helpers it calls. Plain POSIX sh:
# it runs under dash and busybox ash.
RC_CMD=$1 RC_SERVICE=$2 RC_SVCNAME=$3 _sl_rc=$4 _sl_confd=$5
SVCNAME=$RC_SVCNAME
: "${RC_RUNLEVEL:=default}" "${RC_DEFAULTLEVEL:=default}" "${RC_BOOTLEVEL:=boot}"
: "${RC_SVCDIR:=/run/slinit}" "${RC_UNAME:=Linux}" "${RC_SYS:=}" "${RC_LIBEXECDIR:=}"
if [ -z "$RC_LIBEXECDIR" ]; then
	for _sl_d in /usr/libexec/rc /lib/rc /usr/lib/rc; do
		[ -d "$_sl_d/sh" ] && RC_LIBEXECDIR=$_sl_d && break
	done
fi
export RC_CMD RC_SERVICE RC_SVCNAME SVCNAME RC_RUNLEVEL RC_DEFAULTLEVEL \
	RC_BOOTLEVEL RC_SVCDIR RC_UNAME RC_SYS RC_LIBEXECDIR

# What the script does not set must not come from the environment.
unset name description command command_args command_args_background \
	command_args_foreground command_background command_user command_progress \
	pidfile procname directory chroot umask input_file output_log error_log \
	output_logger error_logger capabilities secbits no_new_privs notify ready \
	retry stopsig start_stop_daemon_args supervise_daemon_args supervisor \
	netns vrf respawn_delay respawn_max respawn_period healthcheck_delay \
	healthcheck_timer required_files required_dirs start_inactive rc_ulimit \
	extra_commands extra_started_commands extra_stopped_commands

case ":${PATH:=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin}:" in
*:/sbin:*) ;;
*) PATH=$PATH:/usr/sbin:/sbin ;;
esac
export PATH

_sl_have() { command -v "$1" >/dev/null 2>&1; }

# Messages, unless the commands are installed (slinit-einfo's links).
_sl_have einfo || einfo() { printf ' * %s\n' "$*"; }
_sl_have einfon || einfon() { printf ' * %s' "$*"; }
_sl_have ewarn || ewarn() { printf ' * %s\n' "$*" >&2; }
_sl_have ewarnn || ewarnn() { printf ' * %s' "$*" >&2; }
_sl_have eerror || eerror() { printf ' * %s\n' "$*" >&2; return 1; }
_sl_have eerrorn || eerrorn() { printf ' * %s' "$*" >&2; return 1; }
_sl_have ebegin || ebegin() { printf ' * %s ...\n' "$*"; }
# _sl_end SAY [STATUS [MESSAGE...]]
_sl_end() {
	_sl_say=$1 _sl_r=${2:-0}
	shift
	[ $# -eq 0 ] || shift
	[ "$_sl_r" = 0 ] || [ -z "$*" ] || "$_sl_say" "$*" || :
	return "$_sl_r"
}
_sl_have eend || eend() { _sl_end eerror "$@"; }
_sl_have ewend || ewend() { _sl_end ewarn "$@"; }
_sl_have veinfo || veinfo() { ! yesno "${EINFO_VERBOSE:-no}" || einfo "$@"; }
_sl_have vewarn || vewarn() { ! yesno "${EINFO_VERBOSE:-no}" || ewarn "$@"; }
_sl_have vebegin || vebegin() { ! yesno "${EINFO_VERBOSE:-no}" || ebegin "$@"; }
_sl_have veend || veend() {
	if yesno "${EINFO_VERBOSE:-no}"; then eend "$@"; else return "${1:-0}"; fi
}
eindent() { EINFO_INDENT=$((${EINFO_INDENT:-0} + 2)); export EINFO_INDENT; }
eoutdent() {
	EINFO_INDENT=$((${EINFO_INDENT:-0} - 2))
	[ "$EINFO_INDENT" -ge 0 ] || EINFO_INDENT=0
}

# yesno VALUE, or yesno VARIABLE
_sl_yes() {
	case $1 in
	[Yy][Ee][Ss] | [Tt][Rr][Uu][Ee] | [Oo][Nn] | 1) return 0 ;;
	[Nn][Oo] | [Ff][Aa][Ll][Ss][Ee] | [Oo][Ff][Ff] | 0) return 1 ;;
	esac
	return 2
}
yesno() {
	[ -n "${1:-}" ] || return 1
	_sl_yes "$1"
	_sl_r=$?
	[ "$_sl_r" -eq 2 ] || return "$_sl_r"
	case $1 in
	*[!A-Za-z0-9_]* | [0-9]*) return 2 ;;
	esac
	eval "_sl_v=\${$1:-}"
	_sl_yes "$_sl_v"
}

rc_runlevel() { printf '%s\n' "$RC_RUNLEVEL"; }

get_bootparam() {
	[ -n "${1:-}" ] || return 1
	for _sl_p in $(cat /proc/cmdline 2>/dev/null); do
		case $_sl_p in
		"$1") return 0 ;;
		gentoo=*) case ,${_sl_p#*=}, in *,"$1",*) return 0 ;; esac ;;
		esac
	done
	return 1
}
get_bootparam_value() {
	_sl_o=
	for _sl_p in $(cat /proc/cmdline 2>/dev/null); do
		case $_sl_p in
		"$1"=*)
			case ${2:-first} in
			all) _sl_o=$_sl_o${_sl_o:+${3:- }}${_sl_p#*=} ;;
			last) _sl_o=${_sl_p#*=} ;;
			*) _sl_o=${_sl_o:-${_sl_p#*=}} ;;
			esac
			;;
		esac
	done
	printf '%s\n' "$_sl_o"
}
is_net_fs() {
	case $(awk -v m="$1" '$2 == m { t = $3 } END { print t }' /proc/mounts) in
	afs | ceph | cifs | coda | davfs | gfs | glusterfs | fuse.glusterfs | \
		fuse.sshfs | lustre | ncpfs | nfs | nfs4 | ocfs2 | smb3 | smbfs) return 0 ;;
	esac
	return 1
}

# The state of a service is slinit's to say. Not while the script is only
# read for its dependencies: slinit is loading it, and does not answer.
_sl_state() {
	[ "$RC_CMD" = depend ] ||
		slinitctl --system status "${1:-$RC_SVCNAME}" 2>/dev/null |
		awk '$1 == "State:" { print $2; exit }'
}
service_started() { [ "$(_sl_state "$@")" = STARTED ]; }
service_starting() { [ "$(_sl_state "$@")" = STARTING ]; }
service_stopping() { [ "$(_sl_state "$@")" = STOPPING ]; }
service_stopped() { case $(_sl_state "$@") in STOPPED | '') ;; *) return 1 ;; esac; }
service_inactive() { return 1; }
service_wasinactive() { return 1; }
service_hotplugged() { return 1; }
service_failed() { return 1; }
service_crashed() { return 1; }
mark_service_started() { :; }
mark_service_starting() { :; }
mark_service_stopping() { :; }
mark_service_stopped() { :; }
mark_service_inactive() { :; }
mark_service_failed() { :; }
mark_service_crashed() { :; }

# The values a script keeps from its start to its stop, where
# slinit-svc-value has them.
service_set_value() {
	[ -n "${1:-}" ] || return 1
	_sl_d=$RC_SVCDIR/options/$RC_SVCNAME
	if [ $# -lt 2 ] || [ -z "$2" ]; then
		rm -f "${_sl_d:?}/${1:?}"
	else
		mkdir -p "$_sl_d" && printf '%s' "$2" >"$_sl_d/$1"
	fi
}
service_get_value() {
	[ -n "${1:-}" ] && [ -f "$RC_SVCDIR/options/$RC_SVCNAME/$1" ] || return 1
	cat "$RC_SVCDIR/options/$RC_SVCNAME/$1"
}
save_options() { service_set_value "$@"; }
get_options() { service_get_value "$@"; }

# slinit's own tools under the names the scripts call. An alias, as dash
# takes no function name with a "-" in it. busybox has a start-stop-daemon
# without most of the options.
_sl_ssd=start-stop-daemon _sl_sup=supervise-daemon
_sl_have slinit-start-stop-daemon && _sl_ssd=slinit-start-stop-daemon
_sl_have slinit-supervise-daemon && _sl_sup=slinit-supervise-daemon
case $(readlink -f "$(command -v start-stop-daemon)" 2>/dev/null) in
'' | */busybox*) alias start-stop-daemon="$_sl_ssd" ;;
esac
_sl_have supervise-daemon || alias supervise-daemon="$_sl_sup"
if ! _sl_have checkpath && _sl_have slinit-checkpath; then
	checkpath() { slinit-checkpath "$@"; }
fi
if ! _sl_have shell_var && _sl_have slinit-shell-var; then
	shell_var() { slinit-shell-var "$@"; }
fi
if [ "$RC_CMD" = depend ]; then
	fstabinfo() { :; }
	mountinfo() { :; }
else
	if ! _sl_have fstabinfo && _sl_have slinit-fstabinfo; then
		fstabinfo() { slinit-fstabinfo "$@"; }
	fi
	if ! _sl_have mountinfo && _sl_have slinit-mountinfo; then
		mountinfo() { slinit-mountinfo "$@"; }
	fi
fi
# What is left (is_newer_than, kill_all) from an installed OpenRC.
[ ! -d "$RC_LIBEXECDIR/bin" ] || PATH=$PATH:$RC_LIBEXECDIR/bin

_sl_fail() {
	eerror "$RC_SVCNAME: $*" || :
	exit 1
}

# _sl_opts sets _sl_args to the options start-stop-daemon and
# supervise-daemon share, and _sl_net to what puts the daemon into its
# network. Both are for eval, unquoted, as openrc-run has them: a script
# writes quotes and variables into its settings.
_sl_opts() {
	if [ -n "${ready:-}" ]; then
		ewarn "$RC_SVCNAME: ready=$ready is notify=$ready now" || :
		notify=$ready
	fi
	_sl_q='"' _sl_net=
	if [ -n "${netns:-}${vrf:-}" ]; then
		if ! _sl_have ip; then
			eerror "$RC_SVCNAME: netns and vrf need the ip command" || :
			return 1
		fi
		_sl_net="${netns:+ip netns exec $netns }${vrf:+ip vrf exec $vrf }"
	fi
	_sl_args="${chroot:+ --chroot $chroot}${directory:+ --chdir $directory}\
${input_file:+ --stdin $input_file}${output_log:+ --stdout $output_log}${error_log:+ --stderr $error_log}\
${output_logger:+ --stdout-logger $_sl_q$output_logger$_sl_q}${error_logger:+ --stderr-logger $_sl_q$error_logger$_sl_q}\
${capabilities:+ --capabilities $_sl_q$capabilities$_sl_q}${secbits:+ --secbits $_sl_q$secbits$_sl_q}\
${no_new_privs:+ --no-new-privs}${command_user:+ --user $command_user}${umask:+ --umask $umask}\
${notify:+ --notify $notify}${pidfile:+ --pidfile $pidfile}"
}

_sl_ssd_start() {
	if [ -z "${command:-}" ]; then
		ewarn "$RC_SVCNAME: no command and no start function, nothing to start" || :
		return 0
	fi
	_sl_bg=
	if yesno "${command_background:-}"; then
		if [ -z "${pidfile:-}" ]; then
			eerror "$RC_SVCNAME: command_background needs a pidfile" || :
			return 1
		fi
		if [ -n "${command_args_background:-}" ]; then
			eerror "$RC_SVCNAME: command_background and command_args_background exclude each other" || :
			return 1
		fi
		_sl_bg="--background --make-pidfile"
	fi
	_sl_opts || return 1
	_sl_args="$_sl_bg$_sl_args${procname:+ --name $procname}"
	ebegin "Starting ${name:-$RC_SVCNAME}" || :
	# eval, for the quotes a script writes into its arguments.
	eval "$_sl_net\"\$_sl_ssd\" --start --exec $command $_sl_args ${start_stop_daemon_args:-} -- ${command_args:-} ${command_args_background:-}"
	eend $? "Failed to start ${name:-$RC_SVCNAME}" || return 1
	service_set_value command "$command"
	service_set_value chroot "${chroot:-}"
	service_set_value pidfile "${pidfile:-}"
	service_set_value procname "${procname:-}"
}

# The daemon to stop is the one that was started, whatever conf.d says now.
_sl_saved() {
	_sl_v=$(service_get_value command) && command=$_sl_v
	_sl_v=$(service_get_value chroot) && chroot=$_sl_v
	_sl_v=$(service_get_value pidfile) && pidfile=$_sl_v
	_sl_v=$(service_get_value procname) && procname=$_sl_v
	:
}
_sl_forget() {
	for _sl_k in command chroot pidfile procname; do service_set_value "$_sl_k" ''; done
}

_sl_ssd_stop() {
	_sl_saved
	[ -n "${command:-}${procname:-}${pidfile:-}" ] || return 0
	ebegin "Stopping ${name:-$RC_SVCNAME}" || :
	"$_sl_ssd" --stop ${retry:+--retry} ${retry:-} ${command:+--exec} ${command:-} \
		${procname:+--name} ${procname:-} \
		${pidfile:+--pidfile} ${pidfile:+"${chroot:-}$pidfile"} \
		${stopsig:+--signal} ${stopsig:-}
	eend $? "Failed to stop ${name:-$RC_SVCNAME}" || return 1
	_sl_forget
}

_sl_sup_start() {
	if [ -z "${command:-}" ]; then
		eerror "$RC_SVCNAME: no command to start" || :
		return 1
	fi
	_sl_opts || return 1
	_sl_args="$_sl_args${retry:+ --retry $retry}${respawn_delay:+ --respawn-delay $respawn_delay}\
${respawn_max:+ --respawn-max $respawn_max}${respawn_period:+ --respawn-period $respawn_period}\
${healthcheck_delay:+ --healthcheck-delay $healthcheck_delay}${healthcheck_timer:+ --healthcheck-timer $healthcheck_timer}"
	ebegin "Starting ${name:-$RC_SVCNAME}" || :
	eval "$_sl_net\"\$_sl_sup\" \"\$RC_SVCNAME\" --start $_sl_args ${supervise_daemon_args-${start_stop_daemon_args:-}} $command -- ${command_args:-} ${command_args_foreground:-}"
	eend $? "Failed to start ${name:-$RC_SVCNAME}" || return 1
	service_set_value chroot "${chroot:-}"
	service_set_value pidfile "${pidfile:-}"
}
_sl_sup_stop() {
	_sl_saved
	ebegin "Stopping ${name:-$RC_SVCNAME}" || :
	"$_sl_sup" "$RC_SVCNAME" --stop ${pidfile:+--pidfile} ${pidfile:+"${chroot:-}$pidfile"}
	eend $? "Failed to stop ${name:-$RC_SVCNAME}" || return 1
	_sl_forget
}

_sl_supervised() {
	case ${supervisor:-} in
	'' | start-stop-daemon) return 1 ;;
	supervise-daemon) return 0 ;;
	esac
	ewarn "$RC_SVCNAME: supervisor \"$supervisor\" is not known here, using start-stop-daemon" || :
	return 1
}
default_start() { if _sl_supervised; then _sl_sup_start; else _sl_ssd_start; fi; }
default_stop() { if _sl_supervised; then _sl_sup_stop; else _sl_ssd_stop; fi; }
default_status() {
	case $(_sl_state) in
	STARTED) einfo "status: started" ;;
	STARTING) ewarn "status: starting" || :; return 8 ;;
	STOPPING) ewarn "status: stopping" || :; return 4 ;;
	*) einfo "status: stopped"; return 3 ;;
	esac
}
start() { default_start; }
stop() { default_stop; }
status() { default_status; }

# OpenRC's configuration, exported to the daemon.
# True for a file that is there, however its last command ended.
_sl_source() {
	[ -r "$1" ] && [ ! -d "$1" ] || return 1
	. "$1"
	return 0
}
set -- "$RC_CMD"
set -a
_sl_source "$_sl_rc"
for _sl_f in "$_sl_rc.d"/*.conf; do _sl_source "$_sl_f"; done
# net.eth0 reads conf.d/net first.
case $RC_SVCNAME in
?*.*) _sl_source "$_sl_confd/${RC_SVCNAME%%.*}.$RC_RUNLEVEL" || _sl_source "$_sl_confd/${RC_SVCNAME%%.*}" ;;
esac
_sl_source "$_sl_confd/$RC_SVCNAME.$RC_RUNLEVEL" || _sl_source "$_sl_confd/$RC_SVCNAME"
set +a

if [ "$RC_CMD" = depend ]; then
	_sl_emit() {
		_sl_k=$1
		shift
		set -f
		for _sl_a in $*; do printf '%s %s\n' "$_sl_k" "$_sl_a"; done
		set +f
	}
	need() { _sl_emit need "$@"; }
	use() { _sl_emit use "$@"; }
	want() { _sl_emit want "$@"; }
	after() { _sl_emit after "$@"; }
	before() { _sl_emit before "$@"; }
	provide() { _sl_emit provide "$@"; }
	keyword() { _sl_emit keyword "$@"; }
	config() { :; }
	need_if_exists() {
		for _sl_x; do [ ! -x "${RC_SERVICE%/*}/$_sl_x" ] || need "$_sl_x"; done
	}
	. "$RC_SERVICE" 2>/dev/null || :
	# "after *" names every script there is. Expanded here, where the
	# files are numbers, it names none.
	cd /proc/self/fdinfo 2>/dev/null || :
	! _sl_have depend || depend 2>/dev/null
	# The dependencies the administrator adds in rc.conf or conf.d.
	_sl_n='' _sl_x=$RC_SVCNAME
	while [ -n "$_sl_x" ]; do
		_sl_a=${_sl_x%"${_sl_x#?}"} _sl_x=${_sl_x#?}
		case $_sl_a in [A-Za-z0-9_]) ;; *) _sl_a=_ ;; esac
		_sl_n=$_sl_n$_sl_a
	done
	for _sl_t in need:NEED use:USE want:WANT after:AFTER before:BEFORE provide:PROVIDE keyword:KEYWORD; do
		_sl_u=${_sl_t#*:} _sl_t=${_sl_t%:*}
		eval "_sl_v=\${rc_${_sl_n}_$_sl_t:-\${rc_$_sl_t:-\${RC_${_sl_n}_$_sl_u:-\${RC_$_sl_u:-}}}}"
		_sl_emit "$_sl_t" "$_sl_v"
	done
	exit 0
fi

. "$RC_SERVICE" || _sl_fail "error reading $RC_SERVICE"

_sl_ulimits() {
	while [ $# -ge 2 ]; do
		# In a subshell first: an option the shell does not have ends some.
		if (ulimit "$1" "$2") 2>/dev/null; then
			ulimit "$1" "$2"
		elif [ "$1" != -u ] || ! prlimit --pid $$ --nproc="$2" 2>/dev/null; then # dash has no -u
			ewarn "$RC_SVCNAME: cannot apply ulimit $1 $2" || :
		fi
		shift 2
	done
}
_sl_required() {
	eval "set -- ${required_dirs:-}"
	for _sl_a; do [ -d "$_sl_a" ] || _sl_fail "$_sl_a is not a directory"; done
	eval "set -- ${required_files:-}"
	for _sl_a; do [ -r "$_sl_a" ] || _sl_fail "$_sl_a is not readable"; done
}
_sl_isfunc() { [ "$(command -v "$1" 2>/dev/null)" = "$1" ]; }

_sl_isfunc "$RC_CMD" || _sl_fail "no function $RC_CMD"
case $RC_CMD in
start | stop) _sl_ulimits ${rc_ulimit:-${RC_ULIMIT:-}} ;;
esac
[ "$RC_CMD" != start ] || _sl_required
if _sl_isfunc "${RC_CMD}_pre"; then "${RC_CMD}_pre" || exit $?; fi
"$RC_CMD" || exit $?
if _sl_isfunc "${RC_CMD}_post"; then "${RC_CMD}_post" || exit $?; fi
exit 0
