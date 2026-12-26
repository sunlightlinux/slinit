#compdef slinit-journalctl journalctl
# zsh completion for slinit-journalctl, journalctl
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-journalctl -run TestShippedCompletionsAreCurrent
# Place in a directory in your $fpath, or source directly.

_comp_slinit_journalctl_names() {
    local -a names
    case $1 in
        service) names=( ${(f)"$(timeout 2 "${SLINITCTL:-slinitctl}" list 2>/dev/null | sed 's/^\[.*\] //; s/ (.*//')"} ) ;;
    esac
    compadd -a names
}

_comp_slinit_journalctl() {
    local -a opts verbs verbnames
    local verb w n
    opts=(
        '-I:Query only the latest invocation of -u UNIT'
        '--after-cursor=:Resume strictly after cursor (exclusive)'
        '-a:Show all field values without ellipsizing'
        '--all:Show all field values without ellipsizing'
        '-b:Restrict to a boot (empty or "0" = current, -N = N-th before it, N = N-th'
        '--boot:Restrict to a boot (empty or "0" = current, -N = N-th before it, N = N-th'
        '--case-sensitive=:Override the case heuristic used by -g'
        '-x:Augment MESSAGE with catalog entry text'
        '--catalog:Augment MESSAGE with catalog entry text'
        '-c:Resume at cursor (inclusive)'
        '--cursor=:Resume at cursor (inclusive)'
        '--cursor-file=:Load cursor from FILE at start, persist updated cursor at end'
        '-D:Iterate every *.jsonl / *.jsonl.gz / *.slj under DIR'
        '--directory=:Iterate every *.jsonl / *.jsonl.gz / *.slj under DIR'
        '--disk-usage:Print total bytes across on-disk journals'
        '-k:Show only kernel (kmsg) events'
        '--dmesg:Show only kernel (kmsg) events'
        '--dump-catalog:Dump all catalog entries as text'
        '-T:Drop events with matching SYSLOG_IDENTIFIER (shell pattern, repeatable)'
        '--exclude-identifier=:Drop events with matching SYSLOG_IDENTIFIER (shell pattern, repeatable)'
        '--facility=:Keep entries of these syslog facilities (comma-separated;'
        '-F:Print distinct values seen for NAME across events'
        '--field=:Print distinct values seen for NAME across events'
        '-N:Print the field names\: the known ones, then the others in use'
        '--fields:Print the field names\: the known ones, then the others in use'
        '-i:Read a journal file (binary or JSONL; magic-detected; .gz auto-decompress)'
        '--file=:Read a journal file (binary or JSONL; magic-detected; .gz auto-decompress)'
        '--flush:Migrate volatile /run journal → persistent'
        '-f:Stream new events as they arrive (Ctrl-C to stop)'
        '--follow:Stream new events as they arrive (Ctrl-C to stop)'
        '--force:Allow --setup-keys to overwrite an existing'
        '--fss-key=:key file for --verify (default /etc/slinit/journal-key)'
        '-l:Show full fields (default)'
        '--full:Show full fields (default)'
        '-g:regex on MESSAGE; default case-insensitive if pattern is all-lowercase'
        '--grep=:regex on MESSAGE; default case-insensitive if pattern is all-lowercase'
        '--header:Print journal file / buffer header metadata'
        '-h:Show this help'
        '--help:Show this help'
        '-t:Include events with matching SYSLOG_IDENTIFIER (shell pattern, repeatable)'
        '--identifier=:Include events with matching SYSLOG_IDENTIFIER (shell pattern, repeatable)'
        '--image=:Attach the image via losetup(8), mount ro,'
        '--image-policy=:loose (default) | strict | full colon-'
        '--interval=:Epoch duration for --setup-keys (default 15m)'
        '--invocation=:Filter events by SLINIT_INVOCATION_ID; with -u UNIT also'
        '-n:Show only the last N matching events (0 and all = all; +N = the first N)'
        '--lines=:Show only the last N matching events (0 and all = all; +N = the first N)'
        '--list-boots:List boot IDs the journal buffer covers and exit (-n, -r apply)'
        '--list-catalog:List every catalog MESSAGE_ID, sorted'
        '--list-invocations:With -u UNIT\: list every invocation seen (-n, -r apply),'
        '--list-namespaces:List namespaces detected via'
        '-M:Query a registered containers journal (see'
        '--machine=:Query a registered containers journal (see'
        '-m:Accept for parity; no-op on single-source setups'
        '--merge:Accept for parity; no-op on single-source setups'
        '--namespace=:Filter events by their Namespace tag; when'
        '--no-full:Ellipsize long fields (~256 chars)'
        '-W:Drop hostname column from short outputs'
        '--no-hostname:Drop hostname column from short outputs'
        '--no-legend:Accepted for parity with --list-boots'
        '--no-pager:Accepted for parity; slinit never invokes a pager'
        '--no-tail:Show all matches (inverse of default -n heuristic)'
        '--output-fields=:Restrict verbose/export/JSON to these field keys'
        '-o:Output format\:'
        '--output=:Output format\:'
        '-e:Accepted for parity; no pager currently invoked'
        '--pager-end:Accepted for parity; no pager currently invoked'
        '--pid-file=:Override /run/slinit-journald.pid lookup path'
        '-p:Keep only events at LVL or more urgent (0..7 or emerg..debug)'
        '--priority=:Keep only events at LVL or more urgent (0..7 or emerg..debug)'
        '-q:Suppress info messages (empty file etc.)'
        '--quiet:Suppress info messages (empty file etc.)'
        '--relinquish-var:Close persistent sink, reopen at volatile —'
        '-r:Print newest first (ignored under -f)'
        '--reverse:Print newest first (ignored under -f)'
        '--root=:Prefix applied to filesystem paths (--directory, --disk-usage default)'
        '--rotate:Force rotation via SIGUSR2 (daemon required);'
        '--setup-keys:Mint a fresh sealing key; save to --fss-key'
        '--show-cursor:Print "-- cursor\: s=..;b=.." line after output'
        '-S:Keep only events at or after TIME'
        '--since=:Keep only events at or after TIME'
        '--smart-relinquish-var:--relinquish-var only when /var is a separate'
        '--socket-path=:Override the control socket path'
        '--sync:Force fsync via SIGUSR1 to daemon'
        '--synchronize-on-exit=:'
        '--system:Force system-mode socket (/run/slinit.socket)'
        '--this-boot:Alias for --boot=0'
        '--truncate-newline:Cut MESSAGE at the first newline'
        '-u:Filter by service unit (repeatable — OR-set)'
        '--unit=:Filter by service unit (repeatable — OR-set)'
        '--until=:Keep only events at or before TIME (no short form\:'
        '--update-catalog:Rescan /usr/share/slinit-catalog + friends,'
        '--user:Force user-mode socket ($XDG_RUNTIME_DIR/slinitctl)'
        '-U:Filter by user-scope unit (also forces --user)'
        '--user-unit=:Filter by user-scope unit (also forces --user)'
        '--utc:Render timestamps in UTC instead of local'
        '--vacuum-files=:Keep only the most recent N archived files'
        '--vacuum-size=:Prune rotated files until total on-disk ≤ SIZE'
        '--vacuum-time=:Drop files older than TIME (s/m/h/d/w/M/y)'
        '--verify:Walk FSS TAG chain on --file (binary only); needs --fss-key'
        '--verify-key=:Inline verification token (alternative to'
        '--version:Print version and exit'
    )
    case $words[CURRENT-1] in
        -u|--unit) _comp_slinit_journalctl_names service; return ;;
    esac
    if [[ $PREFIX == -* ]]; then
        _describe -t options option opts
        return
    fi
    _files
}

_comp_slinit_journalctl "$@"
