package util

import (
	"errors"
	"strings"
)

// LoggerArgv is the command of an --stdout-logger or --stderr-logger.
// OpenRC hands it to /bin/sh, and scripts quote in it:
// output_logger="logger -t 'my daemon'". Without anything special to a
// shell the words are the command, so that one that is not there is still
// an error of --start.
func LoggerArgv(spec string) ([]string, error) {
	words := strings.Fields(spec)
	if len(words) == 0 {
		return nil, errors.New("empty logger command")
	}
	if strings.ContainsAny(spec, "|&;<>()$`\\\"'*?[]#~{}!\n") || strings.Contains(words[0], "=") {
		return []string{"/bin/sh", "-c", spec}, nil
	}
	return words, nil
}
