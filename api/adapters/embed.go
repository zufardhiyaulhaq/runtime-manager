// Package adapterspec embeds the OpenAPI files of the services that
// runtime-manager calls. Each file describes the service that an outside team
// builds; its paths are relative to the url in the runtime-manager config.
package adapterspec

import _ "embed"

//go:embed access.yaml
var access []byte

//go:embed approval.yaml
var approval []byte

//go:embed catalog.yaml
var catalog []byte

//go:embed events.yaml
var events []byte

//go:embed inventory.yaml
var inventory []byte

// Files holds each contract file by its name.
var Files = map[string][]byte{
	"access":    access,
	"approval":  approval,
	"catalog":   catalog,
	"events":    events,
	"inventory": inventory,
}
