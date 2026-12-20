package process

import (
	"context"
	"errors"
	"os/user"
	"slices"
	"testing"

	"github.com/sunlightlinux/slinit/internal/nss"
)

// The groups come in the order given, each once; a number takes no look-up,
// one that does not exist is left out, and no telling is an error.
func TestResolveGroups(t *testing.T) {
	old := nss.LookupGroup
	t.Cleanup(func() { nss.LookupGroup = old })
	var dbErr error
	var asked []string
	nss.LookupGroup = func(name string) (*user.Group, error) {
		asked = append(asked, name)
		switch {
		case dbErr != nil:
			return nil, dbErr
		case name == "video":
			return &user.Group{Gid: "39"}, nil
		case name == "audio":
			return &user.Group{Gid: "11"}, nil
		}
		return nil, user.UnknownGroupError(name)
	}
	gids, unknown, err := ResolveGroups(context.Background(), []string{"video", " 4242 ", "nosuch", "", "audio", "39", "4242"})
	if err != nil || !slices.Equal(gids, []uint32{39, 4242, 11}) || !slices.Equal(unknown, []string{"nosuch"}) {
		t.Errorf("%v, unknown %v, %v", gids, unknown, err)
	}
	if !slices.Equal(asked, []string{"video", "nosuch", "audio"}) {
		t.Errorf("looked up %v", asked)
	}
	if gids, _, err := ResolveGroups(context.Background(), []string{" ", ""}); gids != nil || err != nil {
		t.Errorf("nothing given: %v, %v", gids, err)
	}
	dbErr = errors.New("input/output error")
	if gids, _, err := ResolveGroups(context.Background(), []string{"7", "video"}); err == nil || gids != nil {
		t.Errorf("no telling: %v, %v", gids, err)
	}
}
