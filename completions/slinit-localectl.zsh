#compdef slinit-localectl localectl
# zsh completion for slinit-localectl, localectl
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-localectl -run TestShippedCompletionsAreCurrent
# Place in a directory in your $fpath, or source directly.

_comp_slinit_localectl() {
    local -a opts verbs verbnames
    local verb w n
    opts=(
        '-l:Accepted for compatibility'
        '--full:Accepted for compatibility'
        '-h:Show this help'
        '--help:Show this help'
        '--no-ask-password:Accepted for compatibility'
        '--no-convert:Dont convert keyboard mappings'
        '--no-pager:Accepted for compatibility'
        '--version:Show package version'
    )
    verbs=(
        'list-keymaps:Show known virtual console keyboard mappings'
        'list-locales:Show known locales'
        'list-x11-keymap-layouts:Show known X11 keyboard mapping layouts'
        'list-x11-keymap-models:Show known X11 keyboard mapping models'
        'list-x11-keymap-options:Show known X11 keyboard mapping options'
        'list-x11-keymap-variants:Show known X11 keyboard mapping variants'
        'set-keymap:Set console and X11 keyboard mappings'
        'set-locale:Set system locale'
        'set-x11-keymap:[MODEL [VARIANT [OPTIONS]]]'
        'status:Show current locale settings'
    )
    verbnames=( list-keymaps list-locales list-x11-keymap-layouts list-x11-keymap-models list-x11-keymap-options list-x11-keymap-variants set-keymap set-locale set-x11-keymap status )
    if [[ $PREFIX == -* ]]; then
        _describe -t options option opts
        return
    fi
    for w in ${words[2,CURRENT-1]}; do
        if (( ${verbnames[(Ie)$w]} )); then verb=$w; break; fi
    done
    if [[ -z $verb ]]; then
        _describe -t commands command verbs
        return
    fi
}

_comp_slinit_localectl "$@"
