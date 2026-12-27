#compdef slinit-shutdown
# zsh completion for slinit-shutdown
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-shutdown -run TestShippedCompletionsAreCurrent
# Place in a directory in your $fpath, or source directly.

_comp_slinit_shutdown() {
    local -a opts verbs verbnames
    local verb w n
    opts=(
        '-f:minimal shutdown path\: sync + reboot syscall,'
        '--force:minimal shutdown path\: sync + reboot syscall,'
        '--grace=:override the SIGTERM→SIGKILL grace period'
        '-h:halt the machine'
        '--halt:halt the machine'
        '--help:show this help'
        '-i:prompt for the short hostname before proceeding'
        '--interactive:prompt for the short hostname before proceeding'
        '-k:execute kernel loaded via kexec'
        '-n:skip filesystem sync before rebooting'
        '--no-sync:skip filesystem sync before rebooting'
        '--no-wall:do not broadcast the shutdown wall message'
        '-d:do not write a shutdown entry to utmp/wtmp'
        '--no-wtmp:do not write a shutdown entry to utmp/wtmp'
        '-p:power down the machine (default)'
        '--poweroff:power down the machine (default)'
        '-r:reboot the machine'
        '--reboot:reboot the machine'
        '-s:soft-reboot (restart slinit with same arguments)'
        '--system:full cleanup path\: umount, swapoff, sync, reboot'
        '--use-passed-cfd:use the socket fd from SLINIT_CS_FD env var'
        '--version:print the version, as the only argument'
        '-w:write only the shutdown entry to utmp/wtmp,'
        '--wtmp-only:write only the shutdown entry to utmp/wtmp,'
    )
    if [[ $PREFIX == -* ]]; then
        _describe -t options option opts
        return
    fi
    _files
}

_comp_slinit_shutdown "$@"
