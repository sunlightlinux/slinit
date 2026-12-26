# bash completion for slinit-journalctl, journalctl
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-journalctl -run TestShippedCompletionsAreCurrent
# Source this file, or place it in the bash-completion directory.

# _comp_slinit_journalctl_words adds those of its arguments that begin with $cur.
_comp_slinit_journalctl_words() {
    local w
    for w in "$@"; do
        [[ $w == "$cur"* ]] && COMPREPLY+=("$w")
    done
    return 0
}

# _comp_slinit_journalctl_lines adds each line of its input that begins with $cur, as typed
# or shell-quoted, shell-quoted: what is inserted is the name itself.
_comp_slinit_journalctl_lines() {
    local w q
    while IFS= read -r w || [[ -n $w ]]; do
        [[ -n $w ]] || continue
        printf -v q %q "$w"
        [[ $w == "$cur"* || $q == "$cur"* ]] && COMPREPLY+=("$q")
    done
    return 0
}

_comp_slinit_journalctl_names() {
    case "$1" in
        service) timeout 2 "${SLINITCTL:-slinitctl}" list 2>/dev/null | sed 's/^\[.*\] //; s/ (.*//' ;;
    esac
}

_comp_slinit_journalctl() {
    local cur prev verb i n
    COMPREPLY=()
    cur="${COMP_WORDS[COMP_CWORD]}"
    prev="${COMP_WORDS[COMP_CWORD-1]}"
    case "$prev" in
        -u|--unit)
            _comp_slinit_journalctl_lines < <(_comp_slinit_journalctl_names service)
            return 0 ;;
    esac
    if [[ "$cur" == -* ]]; then
        _comp_slinit_journalctl_words '-I' '--after-cursor=' '-a' '--all' '-b' '--boot' '--case-sensitive=' '-x' '--catalog' '-c' '--cursor=' '--cursor-file=' '-D' '--directory=' '--disk-usage' '-k' '--dmesg' '--dump-catalog' '-T' '--exclude-identifier=' '--facility=' '-F' '--field=' '-N' '--fields' '-i' '--file=' '--flush' '-f' '--follow' '--force' '--fss-key=' '-l' '--full' '-g' '--grep=' '--header' '-h' '--help' '-t' '--identifier=' '--image=' '--image-policy=' '--interval=' '--invocation=' '-n' '--lines=' '--list-boots' '--list-catalog' '--list-invocations' '--list-namespaces' '-M' '--machine=' '-m' '--merge' '--namespace=' '--no-full' '-W' '--no-hostname' '--no-legend' '--no-pager' '--no-tail' '--output-fields=' '-o' '--output=' '-e' '--pager-end' '--pid-file=' '-p' '--priority=' '-q' '--quiet' '--relinquish-var' '-r' '--reverse' '--root=' '--rotate' '--setup-keys' '--show-cursor' '-S' '--since=' '--smart-relinquish-var' '--socket-path=' '--sync' '--synchronize-on-exit=' '--system' '--this-boot' '--truncate-newline' '-u' '--unit=' '--until=' '--update-catalog' '--user' '-U' '--user-unit=' '--utc' '--vacuum-files=' '--vacuum-size=' '--vacuum-time=' '--verify' '--verify-key=' '--version'
        if [[ ${#COMPREPLY[@]} -eq 1 && "${COMPREPLY[0]}" == *= ]]; then
            compopt -o nospace 2>/dev/null
        fi
        return 0
    fi
}

complete -o bashdefault -o default -F _comp_slinit_journalctl slinit-journalctl journalctl
