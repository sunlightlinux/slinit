package main

import (
	"fmt"
	"os"
	"strings"
)

// Reloading logind.conf and sleep.conf, drop-ins included (confdirs.go):
// Manager.Reload and SIGHUP, as systemd-logind re-reads its
// configuration on SIGHUP.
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
	// One reload at a time: a D-Bus Reload runs in its own goroutine and
	// can meet a SIGHUP, and two interleaved stop/start pairs left a
	// watcher nobody stopped — every key press then acted twice.
	m.reloadMu.Lock()
	defer m.reloadMu.Unlock()
	buttons := loadButtonConfig()
	sleep := loadSleepConfig()
	m.logConfigLoad(buttons, sleep)
	m.inhibitors.setMax(buttons.InhibitorsMax)
	m.cfgMu.Lock()
	m.buttons = buttons
	m.sleepCfg = &sleep
	m.cfgMu.Unlock()
	m.mu.Lock()
	m.enableWallMessages = buttons.WallMessages // as systemd: a reload resets it
	m.mu.Unlock()
	m.stopWatchers()
	m.startWatchers()
	m.prepareAutoVTs()
	fmt.Fprintln(os.Stderr, "slinit-logind: configuration reloaded")
}

// logConfigLoad reports one reading of the configuration: every
// warning, and with --debug the files read, in the order applied, so an
// operator can see which drop-ins are in force.
func (m *manager) logConfigLoad(buttons buttonConfig, sleep sleepConfig) {
	for _, w := range append(append([]string{}, buttons.Warnings...), sleep.Warnings...) {
		fmt.Fprintf(os.Stderr, "slinit-logind: %s\n", w)
	}
	for _, c := range []struct {
		name    string
		sources []string
	}{{"logind.conf", buttons.Sources}, {"sleep.conf", sleep.Sources}} {
		if len(c.sources) == 0 {
			m.dbgf("%s: no files, defaults", c.name)
		} else {
			m.dbgf("%s: read %s", c.name, strings.Join(c.sources, ", "))
		}
	}
}

// startWatchers starts the button watcher and, when IdleAction= or
// StopIdleSessionSec= asks for it, the idle loop.
func (m *manager) startWatchers() {
	m.watchMu.Lock()
	defer m.watchMu.Unlock()
	cfg := m.buttonCfg()
	m.watcher = newButtonWatcher(m, cfg)
	m.lidWatcher.Store(m.watcher)
	m.watcher.Start()
	if cfg.idleActionOn() || cfg.StopIdleSession > 0 {
		m.idleStop = make(chan struct{})
		go m.runIdleAction(m.idleStop)
	}
}

// stopWatchers stops what startWatchers started.
func (m *manager) stopWatchers() {
	m.watchMu.Lock()
	defer m.watchMu.Unlock()
	if m.watcher != nil {
		m.lidWatcher.Store(nil)
		m.watcher.Stop()
		m.watcher = nil
	}
	if m.idleStop != nil {
		close(m.idleStop)
		m.idleStop = nil
	}
}
