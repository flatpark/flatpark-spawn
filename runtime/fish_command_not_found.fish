# gate: fish's command-not-found hook (README, Shells).
#
# fish loads it from <payload>/share/fish/vendor_functions.d, which the
# preload library appends to XDG_DATA_DIRS in the apps gate is
# switched on for. A fish_command_not_found of the user's own (in
# ~/.config/fish/functions, which comes first) wins. It does what bash's
# command_not_found_handle does: ask gate whether the app's level
# runs the name on the host (--x-shell). fish sets $status to 127 after
# this hook whatever it returns, so a command run on the host this way
# shows its output but not its exit status.

set -g __flatpark_gate_helper (string replace -r '/share/fish/vendor_functions\.d/[^/]*$' '/bin/gate' -- (status current-filename))

function fish_command_not_found
    if test "$FLATPARK_GATE_ENABLE" = 1; and test -x "$__flatpark_gate_helper"
        $__flatpark_gate_helper --x-shell fish $argv
        return
    end
    if functions -q __fish_default_command_not_found_handler
        __fish_default_command_not_found_handler $argv
    else
        printf 'fish: Unknown command: %s\n' $argv[1] >&2
    end
end
