package login

import "time"

// SetStoreTimeout sets the database time limit of Start and returns a func
// that puts the old one back.
func SetStoreTimeout(d time.Duration) (restore func()) {
	old := storeTimeout
	storeTimeout = d
	return func() { storeTimeout = old }
}
