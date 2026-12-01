package main

// What systemd-logind takes from a user's JSON user record for the user
// itself, as opposed to what pam_systemd (and pam_slinit) apply to the
// login: how long the user's service manager outlives their last session
// (stopDelayUSec, over UserStopDelaySec=) and whether a session's
// leftovers are stopped at its end (killProcesses, over
// KillUserProcesses=; true or false decides, unset leaves it to the
// configuration). systemd: logind-user.c user_get_stop_delay(),
// logind-session.c session_stop_scope().
//
// The records are the drop-in files systemd and pam_slinit read; Sunlight
// has no userdbd. The checks are pam_slinit's: a regular file, root's,
// writable by nobody else, for this user (userName), and a uid, if given,
// that is the passwd entry's. perMachine sections that match this
// machine's id or hostname override the top level, in order.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// userdbDirs is systemd's USERDB_DROPIN_DIR_NULSTR, in its order; a
// variable for the tests.
var userdbDirs = []string{"/etc/userdb", "/run/userdb", "/run/host/userdb", "/usr/local/lib/userdb", "/usr/lib/userdb"}

// machineIDPath and hostnameFn are what perMachine matches; variables for the tests.
var (
	machineIDPath = "/etc/machine-id"
	hostnameFn    = os.Hostname
)

// userRecordSettings is what logind reads from a record. nil: not given.
type userRecordSettings struct {
	StopDelayUSec *uint64
	KillProcesses *bool
}

type recordFields struct {
	StopDelayUSec *uint64 `json:"stopDelayUSec"`
	KillProcesses *bool   `json:"killProcesses"`
}

type perMachineEntry struct {
	recordFields
	MatchMachineID    json.RawMessage `json:"matchMachineId"`
	MatchNotMachineID json.RawMessage `json:"matchNotMachineId"`
	MatchHostname     json.RawMessage `json:"matchHostname"`
	MatchNotHostname  json.RawMessage `json:"matchNotHostname"`
}

type userRecordFile struct {
	recordFields
	UserName   string            `json:"userName"`
	UID        *uint32           `json:"uid"`
	PerMachine []json.RawMessage `json:"perMachine"`
}

// matchAny reports whether raw, a JSON string or array of strings, names
// want; machine IDs compare without case.
func matchAny(raw json.RawMessage, want string, id bool) bool {
	if len(raw) == 0 || want == "" {
		return false
	}
	var one string
	var many []string
	if json.Unmarshal(raw, &one) == nil {
		many = []string{one}
	} else if json.Unmarshal(raw, &many) != nil {
		return false
	}
	for _, s := range many {
		if (id && strings.EqualFold(s, want) && len(s) == 32) || (!id && s == want) {
			return true
		}
	}
	return false
}

// applies is systemd's per_machine_match(): any condition that holds.
func (e *perMachineEntry) applies(machineID, hostname string) bool {
	return matchAny(e.MatchMachineID, machineID, true) ||
		(len(e.MatchNotMachineID) > 0 && machineID != "" && !matchAny(e.MatchNotMachineID, machineID, true)) ||
		matchAny(e.MatchHostname, hostname, false) ||
		(len(e.MatchNotHostname) > 0 && hostname != "" && !matchAny(e.MatchNotHostname, hostname, false))
}

func (s *userRecordSettings) merge(f recordFields) {
	if f.StopDelayUSec != nil {
		s.StopDelayUSec = f.StopDelayUSec
	}
	if f.KillProcesses != nil {
		s.KillProcesses = f.KillProcesses
	}
}

// parseUserRecord reads the settings from a record's text for user/uid.
// ok is false when the record is not this user's.
func parseUserRecord(data []byte, user string, uid uint32, machineID, hostname string) (userRecordSettings, bool) {
	var rec userRecordFile
	var s userRecordSettings
	if json.Unmarshal(data, &rec) != nil || rec.UserName != user || (rec.UID != nil && *rec.UID != uid) {
		return s, false
	}
	s.merge(rec.recordFields)
	for _, raw := range rec.PerMachine {
		var e perMachineEntry
		if json.Unmarshal(raw, &e) != nil {
			continue
		}
		if e.applies(machineID, hostname) {
			s.merge(e.recordFields)
		}
	}
	return s, true
}

// loadUserRecord finds and reads user's record. A record that is missing,
// not root's alone, or not this user's gives nothing: the configuration
// then decides, as for a user without a record.
func loadUserRecord(user string, uid uint32) userRecordSettings {
	if user == "" || strings.ContainsRune(user, '/') || user == "." || user == ".." {
		return userRecordSettings{}
	}
	for _, dir := range userdbDirs {
		path := filepath.Join(dir, user+".user")
		// O_NONBLOCK: a FIFO there (only root can put one) would
		// otherwise block the open, under sessionMu, until something
		// wrote to it; it is then refused as not a regular file, as
		// pam_slinit refuses it.
		f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
		if err != nil {
			continue
		}
		defer f.Close()
		st, err := f.Stat()
		sys, _ := st.Sys().(*syscall.Stat_t)
		if err != nil || !st.Mode().IsRegular() || sys == nil || (sys.Uid != 0 && sys.Uid != uint32(os.Geteuid())) ||
			st.Mode().Perm()&0o022 != 0 || st.Size() > 1<<20 {
			return userRecordSettings{}
		}
		data := make([]byte, st.Size())
		if _, err := f.ReadAt(data, 0); err != nil && st.Size() > 0 {
			return userRecordSettings{}
		}
		machineID := ""
		if b, err := os.ReadFile(machineIDPath); err == nil {
			machineID = strings.TrimSpace(string(b))
		}
		hostname, _ := hostnameFn()
		s, _ := parseUserRecord(data, user, uid, machineID, hostname)
		return s
	}
	return userRecordSettings{}
}

// stopDelay is the user's UserStopDelaySec: the record's, or the
// configured one. Negative is infinity, as UserStopDelay keeps it.
func (s userRecordSettings) stopDelay(configured time.Duration) time.Duration {
	if s.StopDelayUSec == nil {
		return configured
	}
	if *s.StopDelayUSec == ^uint64(0) || *s.StopDelayUSec > uint64(1<<63-1)/1000 {
		return -1
	}
	return time.Duration(*s.StopDelayUSec) * time.Microsecond
}

// kill decides whether a session's leftovers are stopped: the record's
// killProcesses when it gives one, else the configuration's answer.
func (s userRecordSettings) kill(configured bool) bool {
	if s.KillProcesses != nil {
		return *s.KillProcesses
	}
	return configured
}
