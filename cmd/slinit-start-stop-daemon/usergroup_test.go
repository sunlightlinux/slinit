package main

import (
	"os"
	"strconv"
	"testing"
)

// command_user="redis:redis" reaches --user as it is. Looking the whole
// of it up as a user name failed every such start.
func TestUserWithGroupMatchesTheUser(t *testing.T) {
	uid := os.Getuid()
	for _, spec := range []string{strconv.Itoa(uid), strconv.Itoa(uid) + ":" + strconv.Itoa(os.Getgid())} {
		m, err := matchCriteriaFrom(Options{MatchUser: spec})
		if err != nil {
			t.Errorf("--user %s: %v", spec, err)
		} else if m.UID != uid {
			t.Errorf("--user %s matches uid %d, want %d", spec, m.UID, uid)
		}
	}
	if _, err := matchCriteriaFrom(Options{MatchUser: "no-such-user-here:0"}); err == nil {
		t.Error("an unknown user was accepted")
	}
}
