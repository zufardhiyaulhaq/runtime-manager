package catalog

// SetAfterAddons sets a function that Apply calls after the per-addon
// transactions and before the audit row. It returns a function that
// removes it.
func SetAfterAddons(f func()) (restore func()) {
	old := afterAddons
	afterAddons = f
	return func() { afterAddons = old }
}
