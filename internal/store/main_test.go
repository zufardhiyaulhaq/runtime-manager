package store_test

import (
	"flag"
	"fmt"
	"os"
	"slices"
	"sync"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/adaptercontract"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
)

// checkedEvents holds each event type whose row oneEvent compared with
// api/adapters/events.yaml.
var checkedEvents = struct {
	sync.Mutex
	types map[string]bool
}{types: map[string]bool{}}

// notFromStore lists the event types of the contract that this package does
// not write.
var notFromStore = []string{"catalog.synced", "catalog.sync_failed", "adapter.check"}

// TestMain fails a full run in which a type of the contract was not checked,
// so a type with no test, or one that nothing writes, shows here.
func TestMain(m *testing.M) {
	code := m.Run()
	if code == 0 && os.Getenv(storetest.URLEnv) != "" && fullRun() {
		missing, err := uncheckedEvents()
		if err != nil || len(missing) > 0 {
			fmt.Printf("FAIL: no test checks the data of these event types of api/adapters/events.yaml: %v, err %v\n", missing, err)
			code = 1
		}
	}
	os.Exit(code)
}

// fullRun says if every test ran.
func fullRun() bool {
	for _, name := range []string{"test.run", "test.skip", "test.list"} {
		if flag.Lookup(name).Value.String() != "" {
			return false
		}
	}
	return !testing.Short() && flag.Lookup("test.count").Value.String() != "0"
}

func uncheckedEvents() ([]string, error) {
	types, err := adaptercontract.EventTypes()
	checkedEvents.Lock()
	defer checkedEvents.Unlock()
	return slices.DeleteFunc(types, func(typ string) bool {
		return checkedEvents.types[typ] || slices.Contains(notFromStore, typ)
	}), err
}
