# fish completion for slinit-localectl, localectl
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-localectl -run TestShippedCompletionsAreCurrent
# Place in ~/.config/fish/completions/ or /usr/share/fish/vendor_completions.d/

for __c in slinit-localectl localectl
    complete -c $__c -f
    complete -c $__c -s l -l full -d 'Accepted for compatibility'
    complete -c $__c -s h -l help -d 'Show this help'
    complete -c $__c -l no-ask-password -d 'Accepted for compatibility'
    complete -c $__c -l no-convert -d 'Dont convert keyboard mappings'
    complete -c $__c -l no-pager -d 'Accepted for compatibility'
    complete -c $__c -l version -d 'Show package version'
    complete -c $__c -n '__fish_use_subcommand' -a list-keymaps -d 'Show known virtual console keyboard mappings'
    complete -c $__c -n '__fish_use_subcommand' -a list-locales -d 'Show known locales'
    complete -c $__c -n '__fish_use_subcommand' -a list-x11-keymap-layouts -d 'Show known X11 keyboard mapping layouts'
    complete -c $__c -n '__fish_use_subcommand' -a list-x11-keymap-models -d 'Show known X11 keyboard mapping models'
    complete -c $__c -n '__fish_use_subcommand' -a list-x11-keymap-options -d 'Show known X11 keyboard mapping options'
    complete -c $__c -n '__fish_use_subcommand' -a list-x11-keymap-variants -d 'Show known X11 keyboard mapping variants'
    complete -c $__c -n '__fish_use_subcommand' -a set-keymap -d 'Set console and X11 keyboard mappings'
    complete -c $__c -n '__fish_use_subcommand' -a set-locale -d 'Set system locale'
    complete -c $__c -n '__fish_use_subcommand' -a set-x11-keymap -d '[MODEL [VARIANT [OPTIONS]]]'
    complete -c $__c -n '__fish_use_subcommand' -a status -d 'Show current locale settings'
end
