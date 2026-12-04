package config

import "testing"

// An empty SocketMode= / SocketUser= / SocketGroup= resets the setting to
// its default (config_parse_mode, config_parse_user_group_compat), as the
// other socket keys here do. The value from the unit must not survive.
func TestSocketEmptyAssignmentResets(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "foo.socket", "[Socket]\nListenStream=/run/foo.sock\n"+
		"SocketMode=0600\nSocketMode=\nSocketUser=5\nSocketUser=\nSocketGroup=6\nSocketGroup=\n")
	desc, _ := sockConvert(t, dir, sockSvc)
	// systemd's default mode is 0666, which the loader writes explicitly.
	if desc.SocketPerms != 0o666 {
		t.Errorf("SocketMode= reset: perms %o, want 666", desc.SocketPerms)
	}
	if desc.SocketUID == 5 {
		t.Errorf("SocketUser= reset: uid still 5")
	}
	if desc.SocketGID == 6 {
		t.Errorf("SocketGroup= reset: gid still 6")
	}
}
