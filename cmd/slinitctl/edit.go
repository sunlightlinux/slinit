package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/pkg/config"
)

// overlayDir is the conf.d directory a daemon started without --conf-dir
// applies (config.defaultOverlayDir; a user instance's is
// config.UserOverlayDir, set in main); edit --overlay and revert write
// there, as cat reads there.
var overlayDir = "/etc/slinit.conf.d"

// cmdEdit implements `slinitctl edit [--overlay] NAME`: finit's
// `initctl edit`, and with --overlay systemctl edit's drop-in form.
//
// The editor works on a copy. Once it exits successfully the copy is
// parsed as the daemon would parse it; one that does not parse is not
// installed (on a terminal the editor is offered again), so a typo cannot
// reach the file PID 1 loads at the next boot. An unchanged copy installs
// nothing and reloads nothing. A changed one replaces the file atomically
// (written beside it, then renamed over it, keeping its mode) and the
// service is reloaded.
//
// Without --overlay the description file itself is edited (what edit
// always did). With --overlay (or --drop-in) the edit goes to
// /etc/slinit.conf.d/NAME, applied on top of the description: the
// packaged file stays as shipped, and revert undoes the edit.
func cmdEdit(conn net.Conn, args []string) error {
	overlay := false
	var rest []string
	for _, a := range args {
		switch a {
		case "--overlay", "--drop-in":
			overlay = true
		case "--full":
			overlay = false
		default:
			rest = append(rest, a)
		}
	}
	if len(rest) != 1 {
		return usagef("usage: slinitctl edit [--overlay] NAME")
	}
	name := rest[0]
	svcPath, err := editDescriptionPath(conn, name)
	if err != nil {
		return err
	}
	// A description that is a symlink (to a packaged file, say) is
	// edited where it points, as the editor would have written through
	// the link: renaming a new file over the link would have replaced it
	// with a private copy that package updates no longer reach.
	if real, err := filepath.EvalSymlinks(svcPath); err == nil && real != svcPath {
		info("edit: %s is a link to %s; editing that (edit --overlay leaves it as shipped)\n", svcPath, real)
		svcPath = real
	}
	target, validate := svcPath, descriptionValidator(name, svcPath)
	if overlay && strings.HasSuffix(svcPath, ".service") {
		// The loader applies /etc/slinit.conf.d overlays to slinit
		// descriptions only; one for a systemd unit would be installed
		// and change nothing.
		return usagef("edit --overlay: %s is a systemd unit; put the change in a drop-in, %s.d/override.conf, or edit the unit", svcPath, svcPath)
	}
	if overlay && overlayDir == "" {
		return fmt.Errorf("edit --overlay: no home directory to keep a user instance's overlays in")
	}
	if overlay {
		target, validate = filepath.Join(overlayDir, name), overlayValidator(name, svcPath)
	}
	old, err := os.ReadFile(target)
	if err != nil && !(overlay && errors.Is(err, os.ErrNotExist)) {
		return fmt.Errorf("edit: %w", err)
	}
	if overlay && len(old) == 0 {
		old = []byte(fmt.Sprintf("# Overlay for %s, applied on top of %s.\n"+
			"# Settings here replace the description's; += appends to a list.\n", name, svcPath))
	}
	edited, err := editUntilValid(editorCommand(), filepath.Base(target), old, validate, stdinIsTerminal(), os.Stdin, os.Stderr)
	if err != nil {
		return err
	}
	if bytes.Equal(edited, old) {
		info("edit: %s unchanged, nothing reloaded\n", target)
		return nil
	}
	if err := installFile(target, edited); err != nil {
		return fmt.Errorf("edit: %w", err)
	}
	info("edit: wrote %s; reloading %s\n", target, name)
	return cmdReload(conn, name)
}

// cmdRevert implements `slinitctl revert NAME`, systemctl revert for
// what edit --overlay makes: it removes /etc/slinit.conf.d/NAME and
// reloads the service, so the description applies as shipped. The
// description file itself and a sibling .override are left alone: they
// may be the only copy.
func cmdRevert(conn net.Conn, args []string) error {
	if len(args) != 1 {
		return usagef("usage: slinitctl revert NAME")
	}
	name := args[0]
	if err := config.ValidateServiceName(name); err != nil {
		return usagef("revert: %v", err)
	}
	if overlayDir == "" {
		return fmt.Errorf("revert: no home directory where a user instance's overlays are kept")
	}
	p := filepath.Join(overlayDir, name)
	if err := os.Remove(p); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			info("revert: %s has no overlay (%s), nothing to do\n", name, p)
			return nil
		}
		return fmt.Errorf("revert: %w", err)
	}
	info("revert: removed %s; reloading %s\n", p, name)
	return cmdReload(conn, name)
}

func editorCommand() string {
	// $VISUAL (systemctl edit's order), $EDITOR, then vi.
	for _, v := range []string{"VISUAL", "EDITOR"} {
		if e := os.Getenv(v); e != "" {
			return e
		}
	}
	return "vi"
}

// editUntilValid runs the editor on a temporary copy of content until it
// exits successfully with something validate accepts, and returns that.
// With ask (a terminal), a copy that does not parse is offered for
// another edit; otherwise, or when declined, it is an error and nothing
// is installed. An editor that fails is an error at once.
func editUntilValid(editor, base string, content []byte, validate func([]byte) error, ask bool, in io.Reader, out io.Writer) ([]byte, error) {
	// The copy keeps the file's name, in a directory of its own: an
	// editor picks its syntax by the name (foo.service), and the name is
	// what the user sees.
	tmpDir, err := os.MkdirTemp("", "slinitctl-edit-")
	if err != nil {
		return nil, fmt.Errorf("edit: %w", err)
	}
	defer os.RemoveAll(tmpDir)
	name := base
	tmp, err := os.OpenFile(filepath.Join(tmpDir, filepath.Base(base)), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, fmt.Errorf("edit: %w", err)
	}
	if _, err := tmp.Write(content); err != nil {
		tmp.Close()
		return nil, fmt.Errorf("edit: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return nil, fmt.Errorf("edit: %w", err)
	}
	answers := bufio.NewReader(in)
	for {
		// The editor value may carry arguments ("code --wait"), as
		// systemctl allows: run it through the shell, the file as $1.
		cmd := exec.Command("/bin/sh", "-c", editor+` "$1"`, "sh", tmp.Name())
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return nil, fmt.Errorf("edit: %s exited %v (nothing installed, change NOT reloaded)", editor, err)
		}
		edited, err := os.ReadFile(tmp.Name())
		if err != nil {
			return nil, fmt.Errorf("edit: %w", err)
		}
		verr := validate(edited)
		if verr == nil {
			return edited, nil
		}
		fmt.Fprintf(out, "slinitctl: edit: %s does not parse: %v\n", name, verr)
		if !ask {
			return nil, fmt.Errorf("edit: not installed: %v", verr)
		}
		fmt.Fprint(out, "Edit again? [Y/n] ")
		line, _ := answers.ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(line)); a == "n" || a == "no" {
			return nil, fmt.Errorf("edit: not installed (the file is unchanged)")
		}
	}
}

// descriptionValidator parses a whole description as the loader does.
// An instance (name@arg) is parsed with its argument; a systemd unit
// (NAME.service) is read as the loader reads one, through the unit
// translation, not as a slinit description.
func descriptionValidator(name, path string) func([]byte) error {
	return func(b []byte) error {
		if strings.HasSuffix(path, ".service") {
			_, err := parseSystemdUnitCopy(name, path, b)
			return err
		}
		var err error
		if base, arg, ok := strings.Cut(name, "@"); ok && arg != "" {
			_, err = config.ParseWithArg(bytes.NewReader(b), base+"@"+arg, path, arg)
		} else {
			_, err = config.Parse(bytes.NewReader(b), name, path)
		}
		return err
	}
}

// overlayValidator parses an overlay on top of the description as it is
// on disk now, which is how the loader applies it.
func overlayValidator(name, descPath string) func([]byte) error {
	return func(b []byte) error {
		f, err := os.Open(descPath)
		if err != nil {
			return err
		}
		defer f.Close()
		var argp *string
		var desc *config.ServiceDescription
		if _, arg, ok := strings.Cut(name, "@"); ok && arg != "" {
			argp = &arg
		}
		switch {
		case strings.HasSuffix(descPath, ".service"):
			var b []byte
			if b, err = os.ReadFile(descPath); err == nil {
				desc, err = parseSystemdUnitCopy(name, descPath, b)
			}
		case argp != nil:
			desc, err = config.ParseWithArg(f, name, descPath, *argp)
		default:
			desc, err = config.Parse(f, name, descPath)
		}
		if err != nil {
			return fmt.Errorf("the description itself: %w", err)
		}
		return config.ParseOverlay(bytes.NewReader(b), name, filepath.Join(overlayDir, name), desc, argp)
	}
}

// installFile replaces path with data atomically: written to a new file
// in the same directory, synced, then renamed over it. The old file's
// mode is kept; a new one is 0644. The directory is created (0755) for
// a first overlay.
func installFile(path string, data []byte) error {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real // replace the file a link names, not the link
	}
	dir := filepath.Dir(path)
	mode := os.FileMode(0o644)
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
	} else if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".slinitctl-edit-*")
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			os.Remove(tmp.Name())
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	ok = true
	return nil
}

func stdinIsTerminal() bool {
	_, err := unix.IoctlGetTermios(int(os.Stdin.Fd()), unix.TCGETS)
	return err == nil
}

// parseSystemdUnitCopy reads content as the systemd unit at path would
// be read by the instance slinitctl addresses: written under the unit's
// own name in a scratch directory, with path's directory searched for
// its drop-ins.
func parseSystemdUnitCopy(name, path string, content []byte) (*config.ServiceDescription, error) {
	dir, err := os.MkdirTemp("", "slinitctl-unit-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	tmp := filepath.Join(dir, filepath.Base(path))
	if err := os.WriteFile(tmp, content, 0o600); err != nil {
		return nil, err
	}
	return config.SystemdUnitToServiceDescriptionFor(config.CurrentManagerScope(catUserScope), tmp,
		strings.TrimSuffix(name, ".service"), filepath.Dir(path))
}
