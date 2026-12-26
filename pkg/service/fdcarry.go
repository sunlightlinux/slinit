package service

import (
	"maps"
	"slices"
	"sync"

	"github.com/sunlightlinux/slinit/internal/unixsock"
	"github.com/sunlightlinux/slinit/pkg/process"
)

// carriedFDs is what came over a soft reboot, by service.
type carriedFDs struct {
	mu     sync.Mutex
	stores map[string][]process.FDStoreEntry
	closer unixsock.FDCloser
}

// PreservedFDs returns what the services keep in their fd stores beyond
// their stop (file-descriptor-store-preserve), for the slinit that a soft
// reboot executes. Of on-success only that of a service which has stopped:
// before that nobody knows how it ends. What came over the last soft reboot
// for a service that has not been loaded since is among it: another one may
// be asked for before that, in the menu of a failed boot.
func (ss *ServiceSet) PreservedFDs() map[string][]process.FDStoreEntry {
	stores := make(map[string][]process.FDStoreEntry)
	ss.carried.mu.Lock()
	maps.Copy(stores, ss.carried.stores)
	ss.carried.mu.Unlock()
	for _, svc := range ss.ListServices() {
		sr := svc.Record()
		if sr.fdStore == nil || sr.fdStorePreserve != "yes" &&
			(sr.fdStorePreserve != "on-success" || sr.state.Load() != StateStopped) {
			continue
		}
		if entries := sr.fdStore.Entries(); len(entries) > 0 {
			stores[svc.Name()] = entries
		}
	}
	return stores
}

// SetCarriedFDs gives the set the descriptors that services stored before
// a soft reboot. Each service gets its own when it is loaded.
func (ss *ServiceSet) SetCarriedFDs(stores map[string][]process.FDStoreEntry) {
	ss.carried.mu.Lock()
	defer ss.carried.mu.Unlock()
	ss.carried.stores = stores
}

// CarriedFDServices names the services whose descriptors still wait for
// them to be loaded.
func (ss *ServiceSet) CarriedFDServices() []string {
	ss.carried.mu.Lock()
	defer ss.carried.mu.Unlock()
	return slices.Sorted(maps.Keys(ss.carried.stores))
}

// AdoptCarriedFDs puts into svc's store what it had there before the soft
// reboot. The loader calls it for a service it has loaded, before anything
// can start it.
func (ss *ServiceSet) AdoptCarriedFDs(svc Service) {
	ss.carried.mu.Lock()
	entries := ss.carried.stores[svc.Name()]
	delete(ss.carried.stores, svc.Name())
	ss.carried.mu.Unlock()
	sr := svc.Record()
	for _, e := range entries {
		if sr.fdStore == nil {
			sr.fdCloser.Close(e.File) // no file-descriptor-store-max any more
		} else if err := sr.fdStore.Add(e); err != nil {
			ss.logger.Error("Service '%s': stored fd %q not kept: %v", svc.Name(), e.Name, err)
		}
	}
	if len(entries) > 0 && sr.fdStore != nil {
		ss.logger.Info("Service '%s': fd store has %d fd(s) from before the soft reboot", svc.Name(), sr.fdStore.Len())
	}
}

// DropCarriedFDs closes those of a service that cannot be loaded.
func (ss *ServiceSet) DropCarriedFDs(name string) {
	ss.carried.mu.Lock()
	entries := ss.carried.stores[name]
	delete(ss.carried.stores, name)
	ss.carried.mu.Unlock()
	for _, e := range entries {
		ss.carried.closer.Close(e.File)
	}
}
