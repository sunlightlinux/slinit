package hostname

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// MachineTagsDirs are the machine-tags.d directories, in order of
// precedence: a file hides those of the same name further down. A
// variable for the tests.
var MachineTagsDirs = []string{
	"/etc/machine-tags.d", "/run/machine-tags.d",
	"/usr/local/lib/machine-tags.d", "/usr/lib/machine-tags.d",
}

// ApplyTagsConfig applies the *.tags files of MachineTagsDirs to tags, as
// systemd 263's machine-tags.d(5): all files in the order of their names,
// in each the words of the lines that are not comments, NAME or +NAME
// adding a tag (replacing one with the same key) and -PATTERN removing
// those that match. An empty file, or a link to /dev/null, hides the ones
// of its name. warn is told of each word that is no tag and is ignored.
func ApplyTagsConfig(tags []string, warn func(string)) ([]string, error) {
	files := map[string]string{}
	for _, dir := range MachineTagsDirs {
		ents, err := os.ReadDir(dir)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, e := range ents {
			name := e.Name()
			if _, ok := files[name]; ok || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".tags") {
				continue
			}
			p := filepath.Join(dir, name)
			fi, err := os.Stat(p)
			if err != nil {
				warn(err.Error())
				continue
			}
			switch {
			case fi.Mode().IsRegular():
				files[name] = p
			case isDevNull(p):
				files[name] = ""
			}
		}
	}
	out := slices.Clone(tags)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		p := files[name]
		if p == "" {
			continue
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		for n, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || line[0] == '#' || line[0] == ';' {
				continue
			}
			for _, word := range strings.Fields(line) {
				tag, remove := strings.CutPrefix(word, "-")
				if !remove {
					tag = strings.TrimPrefix(word, "+")
				}
				switch {
				case remove && (ValidTag(tag) || strings.ContainsAny(tag, "*?[")):
					out = RemoveTags(out, []string{tag})
				case !remove && ValidTag(tag):
					key := tagKey(tag)
					out = slices.DeleteFunc(out, func(t string) bool { return tagKey(t) == key })
					out = append(out, tag)
				default:
					warn(fmt.Sprintf("%s:%d: invalid machine tag %q ignored", p, n+1, word))
				}
			}
		}
	}
	return NormalizeTags(out)
}

func isDevNull(path string) bool {
	target, err := filepath.EvalSymlinks(path)
	return err == nil && target == os.DevNull
}
