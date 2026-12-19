package process

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/sunlightlinux/slinit/pkg/envfile"
	"github.com/sunlightlinux/slinit/pkg/posixglob"
)

// openRegular opens path for reading and refuses anything but a
// regular file. These files are read by PID 1 with the service set's
// lock held: a FIFO would block the open until something opened its
// other end, and a device such as /dev/zero would be read without end.
// O_NONBLOCK makes the open of a FIFO return at once; it has no effect
// on the read of a regular file.
func openRegular(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !fi.Mode().IsRegular() && !isDevNull(fi) {
		f.Close()
		return nil, fmt.Errorf("%s: not a regular file (%s)", path, fi.Mode().Type())
	}
	return f, nil
}

// isDevNull reports whether fi is /dev/null, which every reader of
// these files has always taken as an empty file (an env-dir entry
// linked to it unsets the variable, as in runit).
func isDevNull(fi os.FileInfo) bool {
	null, err := os.Stat(os.DevNull)
	return err == nil && os.SameFile(fi, null)
}

// What is read of an env-file or env-dir, which may be the service's
// user's, with the scheduling lock held: 1 MiB of short variables takes
// some 20 ms. The kernel takes no string above 128 KiB.
const (
	maxEnvFile     = 1 << 20 // also all of an env-dir
	maxEnvDirValue = 128 << 10
	maxEnvDir      = 4096 // entries
)

// ReadEnvFile reads a file of KEY=VALUE environment variable assignments.
// Lines starting with '#' and blank lines are skipped.
// Supports meta-commands: !clear, !unset VAR..., !import VAR...
// Returns a map of key→value pairs.
func ReadEnvFile(path string) (map[string]string, error) {
	return ReadEnvFileWithOrigEnv(path, nil)
}

// ReadEnvFileWithOrigEnv reads an env-file with support for meta-commands
// that reference the original (parent) environment.
//
// Meta-commands (dinit-compatible):
//   - !clear         — clear all previously set variables
//   - !unset VAR ... — unset specific variables
//   - !import VAR ...— import specific variables from origEnv
//
// origEnv is the original environment before any env-file processing.
// If nil, os.Environ() is used as fallback for !import.
func ReadEnvFileWithOrigEnv(path string, origEnv []string) (map[string]string, error) {
	return readEnvFile(path, origEnv, openRegular)
}

// OptionalEnvFile takes the "-" off an env-file written -/path, systemd's
// mark for a file that need not exist, and reports whether it had one. A
// relative path that starts with "-" is a path, as it always was.
func OptionalEnvFile(path string) (string, bool) {
	if strings.HasPrefix(path, "-/") {
		return path[1:], true
	}
	return path, false
}

// ReadSystemdEnvFile reads an env-file of a service with env-file-format =
// systemd: the syntax of systemd's EnvironmentFile= (pkg/envfile), and
// path may be a glob pattern, its files read in order.
func ReadSystemdEnvFile(path string) (map[string]string, error) {
	paths := []string{path}
	if strings.ContainsAny(path, "*?[") {
		if paths = posixglob.Glob(path); len(paths) == 0 {
			return nil, fmt.Errorf("open env-file: no file matches %s: %w", path, fs.ErrNotExist)
		}
	}
	env := make(map[string]string)
	var firstErr error
	for _, p := range paths {
		b, err := readRegular(p)
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("read env-file: %w", err)
			}
			continue
		}
		for k, v := range envfile.Map(b) {
			env[k] = v
		}
	}
	if len(env) == 0 && firstErr != nil {
		return nil, firstErr
	}
	return env, nil
}

// readRegular reads a regular file of at most maxEnvFile bytes.
func readRegular(path string) ([]byte, error) {
	f, err := openRegular(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxEnvFile+1))
	if err == nil && len(b) > maxEnvFile {
		return nil, fmt.Errorf("%s is larger than %d MiB", path, maxEnvFile>>20)
	}
	return b, err
}

// ReadStartupEnvFile reads slinit's own --env-file. That is read once,
// before any service is managed and with no lock held, so unlike a
// service's env-file it may be a pipe (`slinit -u --env-file <(...)`)
// and is opened as a plain file.
func ReadStartupEnvFile(path string) (map[string]string, error) {
	return readEnvFile(path, nil, os.Open)
}

func readEnvFile(path string, origEnv []string, open func(string) (*os.File, error)) (map[string]string, error) {
	f, err := open(path)
	if err != nil {
		return nil, fmt.Errorf("open env-file: %w", err)
	}
	defer f.Close()

	// Build lookup for original environment
	orig := make(map[string]string)
	if origEnv == nil {
		origEnv = os.Environ()
	}
	for _, e := range origEnv {
		if idx := strings.IndexByte(e, '='); idx > 0 {
			orig[e[:idx]] = e[idx+1:]
		}
	}

	env := make(map[string]string)
	lr := &io.LimitedReader{R: f, N: maxEnvFile + 1}
	scanner := bufio.NewScanner(lr)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		// Meta-commands
		if strings.HasPrefix(line, "!") {
			fields := strings.Fields(line)
			if len(fields) == 0 {
				continue
			}
			switch fields[0] {
			case "!clear":
				// Clear all previously set variables
				env = make(map[string]string)
			case "!unset":
				// Unset specific variables
				for _, varName := range fields[1:] {
					delete(env, varName)
				}
			case "!import":
				// Import specific variables from original environment
				for _, varName := range fields[1:] {
					if val, ok := orig[varName]; ok {
						env[varName] = val
					}
				}
			default:
				// Unknown meta-command, skip
			}
			continue
		}

		idx := strings.IndexByte(line, '=')
		if idx < 0 {
			continue // skip lines without '='
		}
		key := line[:idx]
		value := line[idx+1:]
		env[key] = value
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read env-file: %w", err)
	}
	if lr.N == 0 {
		return nil, fmt.Errorf("read env-file: %s is larger than %d MiB", path, maxEnvFile>>20)
	}
	return env, nil
}

// readFirstLine reads f, which is path, up to and with its first newline,
// in small pieces: an env-dir may hold many large files.
func readFirstLine(f io.Reader, path string) ([]byte, error) {
	r := bufio.NewReaderSize(io.LimitReader(f, maxEnvDirValue+1), 4096)
	data, err := r.ReadBytes('\n')
	if err == io.EOF {
		err = nil
		if len(data) > maxEnvDirValue {
			err = fmt.Errorf("%s: the value is longer than %d KiB", path, maxEnvDirValue>>10)
		}
	}
	return data, err
}

// ReadEnvDir reads environment variables from a directory (runit envdir style).
// Each file in the directory defines one variable:
//   - File name = variable name
//   - First line of file content = variable value
//   - Empty file = unset the variable (returned with empty value and unset=true)
//   - Trailing whitespace is trimmed from values
//   - NUL bytes in values are replaced with newlines
//
// Returns a map of key→value pairs. Empty values mean "unset this var".
// A file that cannot be read costs its own variable only: the others are
// returned along with an error that names it.
func ReadEnvDir(dirPath string) (map[string]string, error) {
	// O_DIRECTORY: a FIFO put there, by a user who may write the directory
	// above it, would block the open, and PID 1 with it.
	dir, err := os.OpenFile(dirPath, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("read env-dir: %w", err)
	}
	entries, err := dir.ReadDir(maxEnvDir + 1)
	dir.Close()
	if err != nil && err != io.EOF {
		return nil, fmt.Errorf("read env-dir: %w", err)
	}
	if len(entries) > maxEnvDir {
		return nil, fmt.Errorf("read env-dir: %s has more than %d entries", dirPath, maxEnvDir)
	}
	slices.SortFunc(entries, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })

	env := make(map[string]string, len(entries))
	var errs []error
	total := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		// Skip hidden files and files with '=' in name
		if strings.HasPrefix(name, ".") || strings.ContainsRune(name, '=') {
			continue
		}

		filePath := filepath.Join(dirPath, name)
		f, err := openRegular(filePath)
		if err != nil {
			// Not worth a word: a dangling link, or what is no regular
			// file (a link to a directory).
			var failed *fs.PathError
			if errors.As(err, &failed) && !errors.Is(err, fs.ErrNotExist) {
				errs = append(errs, fmt.Errorf("read env-dir: %w", err))
			}
			continue
		}
		data, err := readFirstLine(f, filePath)
		f.Close()
		if total += len(name) + len(data); total > maxEnvFile {
			return nil, fmt.Errorf("read env-dir: %s holds more than %d MiB", dirPath, maxEnvFile>>20)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("read env-dir: %w", err))
			continue
		}

		if len(data) == 0 {
			// Empty file means unset
			env[name] = ""
			continue
		}

		// Take first line only
		value := string(data)
		if idx := strings.IndexByte(value, '\n'); idx >= 0 {
			value = value[:idx]
		}
		// Replace NUL bytes with newlines (runit convention)
		value = strings.ReplaceAll(value, "\x00", "\n")
		// Trim trailing whitespace
		value = strings.TrimRight(value, " \t")

		env[name] = value
	}
	return env, errors.Join(errs...)
}

// pathSelf is the uid, besides root, whose symlinks PID 1 follows on a
// lock-file path (safepath's rule): its own euid. Tests set it to 0.
var pathSelf = func() uint32 { return uint32(os.Geteuid()) }
