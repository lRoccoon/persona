// Package pluginlease binds a plugin run's lease-expired notice to that run and serializes the notice with
// lifecycle replacement.
//
//persona:layer library
package pluginlease

import "sync"

// Current reports whether target is still the registered run for its id and is expired.
func Current[Run comparable](current, target Run, expired bool) bool {
	return current == target && expired
}

// Notice delivers a run's lease-expired event only while it is still the registered expired instance. The
// lifecycle lock is held from the instance check through the enqueue, so a replacement cannot interleave
// between them and a replaced run stays silent.
func Notice(lifecycle sync.Locker, check func() (notify func(string, any), current bool), event string, params any) bool {
	lifecycle.Lock()
	defer lifecycle.Unlock()
	notify, current := check()
	if !current {
		return false
	}
	if notify != nil {
		notify(event, params)
	}
	return true
}
