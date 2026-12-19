package metrics

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// A service is named after its file, and a file name need not be UTF-8.
// The exposition format must be: one such name made a scraper refuse the
// whole document, the metrics of every other service with it.
func TestRenderIsUTF8WhateverTheNames(t *testing.T) {
	ss := testSet(t)
	ss.AddService(service.NewInternalService(ss, "caf\xe9"))
	var b strings.Builder
	if err := Render(&b, ss, "test"); err != nil {
		t.Fatal(err)
	}
	if !utf8.ValidString(b.String()) {
		t.Error("the document is not valid UTF-8")
	}
	if got := sample(b.String(), "slinit_service_up{service=\"caf\uFFFD\"}"); got != "0" {
		t.Errorf("the service's own series: %q", got)
	}
}
