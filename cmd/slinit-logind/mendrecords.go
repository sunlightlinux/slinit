package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// mendRecords puts right, before anything is exported, the records the
// last slinit-logind left that this one cannot use. The daemon replaces
// them whole, so none is ever half written by it; what is left is one
// edited by hand, or written by another version with a field of another
// type.
//
// A session whose record says nothing, or says it is another session,
// cannot be ended: nothing knows its leader. It was in no list, yet
// GetSession found it, and its record for sd-login stayed, so polkit and
// the desktops went on seeing a session. It goes, with that record;
// sweepOrphanScopes takes its scope once that is empty, so a program still
// in it runs on.
//
// A user whose record cannot be read, or was not written yet when the
// daemon ended, gets one from a session of theirs, without which the
// session named a User object that was not there. With no session it goes.
func mendRecords() {
	sessionMu.Lock()
	defer sessionMu.Unlock()
	files, _ := filepath.Glob(filepath.Join(stateRoot, "sessions", "*.json"))
	for _, f := range files {
		id := strings.TrimSuffix(filepath.Base(f), ".json")
		if usable(f, func(r SessionRecord) bool { return r.ID == id }) {
			continue
		}
		fmt.Fprintf(os.Stderr, "slinit-logind: the record of session %q cannot be used, dropping the session\n", id)
		if validSessionID(id) {
			_ = os.Remove(compatSessionFile(id))
		}
		_ = os.Remove(f)
		sessionRecords.forget(f)
	}

	files, _ = filepath.Glob(filepath.Join(stateRoot, "users", "*.json"))
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".json")
		if usable(f, func(r UserRecord) bool { return strconv.FormatUint(uint64(r.UID), 10) == name }) {
			continue
		}
		fmt.Fprintf(os.Stderr, "slinit-logind: the record of user %q cannot be used, dropping it\n", name)
		if uid, err := strconv.ParseUint(name, 10, 32); err == nil {
			_ = os.Remove(compatUserFile(uint32(uid)))
		}
		_ = os.Remove(f)
		userRecords.forget(f)
	}
	for _, s := range loadSessionRecords() {
		if fileExists(userFile(s.UserID)) {
			continue
		}
		_ = writeJSONAtomic(userFile(s.UserID), UserRecord{
			UID:         s.UserID,
			Name:        s.UserName,
			Slice:       fmt.Sprintf("/sys/fs/cgroup/user.slice/user-%d.slice", s.UserID),
			RuntimePath: s.RuntimePath,
			CreatedAt:   s.CreatedAt,
			CreatedMono: s.CreatedMono,
		})
	}
}

// usable says whether the record at path can be read and is the one its
// name says. One that could not be looked at (no memory, no descriptor)
// is given the benefit of the doubt: a session is not dropped for that.
func usable[T any](path string, named func(T) bool) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return true
	}
	var rec T
	return json.Unmarshal(b, &rec) == nil && named(rec)
}
