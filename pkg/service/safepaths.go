package service

import "os"

// pathSelf is the uid, besides root, whose symlinks PID 1 follows on a
// path named in a service description (log-file, socket-listen): its own
// euid, so a user instance follows its own user's links as before. Tests
// set it to 0 to stand for a root PID 1 among the test user's files.
var pathSelf = func() uint32 { return uint32(os.Geteuid()) }
