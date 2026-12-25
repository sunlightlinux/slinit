# shellcheck shell=dash disable=SC1090
# Read before a runit script that calls sv(8): sh -c THIS SCRIPT [ARGS].
# Nothing runs runsv under slinit, so sv always failed. This one asks
# slinitctl, by the last part of the service's path, as slinit names it;
# the log service of NAME, NAME/log, is NAME-log.
_sv_name() {
	_sv_n=${1%/}
	case $_sv_n in
	. | ./*) _sv_n=$PWD${_sv_n#.} ;;
	.. | ../*) _sv_n=${PWD%/*}${_sv_n#..} ;;
	esac
	case $_sv_n in
	/etc/sv/log | */service/log) ;;
	*/log) _sv_n=${_sv_n%/log}-log ;;
	esac
	_sv_n=${_sv_n##*/}
}
_sv_up() {
	_sv_i=0
	until slinitctl --system is-started "$1" >/dev/null 2>&1; do
		[ "$_sv_i" -lt "$_sv_wait" ] || return 1
		_sv_i=$((_sv_i + 1))
		sleep 1
	done
}
sv() {
	_sv_wait=${SVWAIT:-7} _sv_r=0
	while :; do
		case ${1:-} in
		-w) _sv_wait=${2:-7}; shift 2 || return 100 ;;
		-w*) _sv_wait=${1#-w}; shift ;;
		-?*) shift ;;
		*) break ;;
		esac
	done
	[ $# -ge 2 ] || return 100
	_sv_cmd=$1
	shift
	for _sv_n; do
		_sv_name "$_sv_n"
		# --no-wait: a script of the service itself may ask, and slinit
		# waits for the script.
		case $_sv_cmd in
		check) _sv_up "$_sv_n" ;;
		s | status) slinitctl --system is-started "$_sv_n" ;;
		o | once) slinitctl --system once "$_sv_n" ;;
		u | up) slinitctl --system --no-wait start "$_sv_n" ;;
		start) slinitctl --system --no-wait start "$_sv_n" >/dev/null && _sv_up "$_sv_n" ;;
		d | down | stop | force-stop | shutdown | force-shutdown | x | exit)
			slinitctl --system --no-wait stop "$_sv_n" ;;
		restart | force-restart | try-restart) slinitctl --system --no-wait restart "$_sv_n" ;;
		h | hup | reload | force-reload) slinitctl --system signal HUP "$_sv_n" ;;
		t | term) slinitctl --system signal TERM "$_sv_n" ;;
		a | alarm) slinitctl --system signal ALRM "$_sv_n" ;;
		i | interrupt) slinitctl --system signal INT "$_sv_n" ;;
		q | quit) slinitctl --system signal QUIT "$_sv_n" ;;
		k | kill) slinitctl --system signal KILL "$_sv_n" ;;
		1) slinitctl --system signal USR1 "$_sv_n" ;;
		2) slinitctl --system signal USR2 "$_sv_n" ;;
		p | pause) slinitctl --system pause "$_sv_n" ;;
		c | cont) slinitctl --system continue "$_sv_n" ;;
		*) return 100 ;;
		esac || _sv_r=$((_sv_r + 1))
	done
	return "$_sv_r"
}
. "$0"
