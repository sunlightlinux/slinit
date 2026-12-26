package completion

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// checkMan fails for an option or verb the tool has and its man page
// (doc/man/NAME.N.md, two levels up from the tool's package) does not
// name.
func checkMan(t testing.TB, name string, opts []Opt, verbs []Verb) {
	t.Helper()
	pages, err := filepath.Glob(filepath.Join("..", "..", "doc", "man", name+".[1-8].md"))
	if err != nil || len(pages) != 1 {
		t.Errorf("%s: want one man page in doc/man, have %v (%v)", name, pages, err)
		return
	}
	b, err := os.ReadFile(pages[0])
	if err != nil {
		t.Fatal(err)
	}
	page := plainMarkdown(string(b))
	has := func(word string) bool {
		return regexp.MustCompile(`(^|[^A-Za-z0-9-])` + regexp.QuoteMeta(word) + `($|[^A-Za-z0-9-])`).MatchString(page)
	}
	for _, o := range opts {
		for _, s := range o.spellings() {
			// The flag package takes one dash or two.
			if !has(s) && !(strings.HasPrefix(s, "--") && has(s[1:])) {
				t.Errorf("%s: option %s is not in %s", name, s, filepath.Base(pages[0]))
			}
		}
	}
	for _, v := range verbs {
		if !has(v.Name) {
			t.Errorf("%s: command %s is not in %s", name, v.Name, filepath.Base(pages[0]))
		}
	}
}

// plainMarkdown drops the escapes and emphasis marks around words.
func plainMarkdown(s string) string {
	return strings.NewReplacer(`\`, "", "*", "", "`", "", "_", " ").Replace(s)
}
