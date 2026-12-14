package store

// CheckRunningOnboards is the second step of CheckServer, with the uses that
// the first step read.
func (t *Tx) CheckRunningOnboards(uses []ServerUse, name, instance, server string) error {
	return t.checkRunningOnboards(uses, name, instance, server)
}
