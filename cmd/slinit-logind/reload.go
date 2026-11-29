package main

import (
	"fmt"
	"os"
)

// Reloading logind.conf and sleep.conf: Manager.Reload and SIGHUP, as
// systemd-logind re-reads its configuration on SIGHUP.
//
// The handlers read the configuration through buttonCfg and sleepConf at
// every use, so they follow at once. The button watcher and the idle
// loop were built from the configuration they started with: they are
// stopped and started again. The new watcher opens its holdoff window,
// as at start-up, so a lid that reads closed is not acted on the moment
// the file is saved.

// reloadConfig reads both files and swaps them in. A value that does
// not parse keeps its default, as at start, and says so.
func (m *manager) reloadConfig() {
	buttons := loadButtonConfig()
	sleep := loadSleepConfig()
	for _, w := range append(append([]string{}, buttons.Warnings...), sleep.Warnings...) {
		fmt.Fprintf(os.Stderr, "slinit-logind: %s\n", w)
	}
	m.cfgMu.Lock()
	m.buttons = buttons
	m.sleepCfg = &sleep
	m.cfgMu.Unlock()
	m.stopWatchers()
	m.startWatchers()
	fmt.Fprintln(os.Stderr, "slinit-logind: configuration reloaded")
}

// startWatchers starts the button watcher and, when IdleAction= or
// StopIdleSessionSec= asks for it, the idle loop.
func (m *manager) startWatchers() {
	cfg := m.buttonCfg()
	m.watchMu.Lock()
	defer m.watchMu.Unlock()
	m.watcher = newButtonWatcher(m, cfg)
	m.watcher.Start()
	if cfg.IdleAction != actionIgnore || cfg.StopIdleSession > 0 {
		m.idleStop = make(chan struct{})
		go m.runIdleAction(m.idleStop)
	}
}

// stopWatchers stops what startWatchers started.
func (m *manager) stopWatchers() {
	m.watchMu.Lock()
	defer m.watchMu.Unlock()
	if m.watcher != nil {
		m.watcher.Stop()
		m.watcher = nil
	}
	if m.idleStop != nil {
		close(m.idleStop)
		m.idleStop = nil
	}
}
