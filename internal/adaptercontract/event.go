package adaptercontract

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// eventData names the schema in events.yaml of the data of an event, by the
// family of its type: the part before the dot.
var eventData = map[string]string{
	"operation": "EventDataOperation",
	"cluster":   "EventDataCluster",
	"instance":  "EventDataInstance",
	"breaker":   "EventDataBreaker",
	"orphan":    "EventDataOrphan",
	"catalog":   "EventDataCatalog",
	"adapter":   "EventDataCheck",
}

// EventTypes lists the event types of the contract "events".
func EventTypes() ([]string, error) {
	doc, err := Load("events")
	if err != nil {
		return nil, err
	}
	typ := doc.Components.Schemas["EventType"]
	if typ == nil {
		return nil, &fileError{name: "events", err: fmt.Errorf("no schema EventType")}
	}
	// The schema is anyOf the list of today and any string, so that a server
	// made from the file takes a later type.
	var out []string
	for _, part := range typ.Value.AnyOf {
		for _, v := range part.Value.Enum {
			s, ok := v.(string)
			if !ok {
				return nil, &fileError{name: "events", err: fmt.Errorf("the type %v is not a string", v)}
			}
			out = append(out, s)
		}
	}
	return out, nil
}

// EventDataSchema gives the schema of the data of an event of type typ. Do not
// change it.
func EventDataSchema(typ string) (*openapi3.Schema, error) {
	types, err := EventTypes()
	if err != nil {
		return nil, err
	}
	if !slices.Contains(types, typ) {
		return nil, plainError("event type: not in the contract")
	}
	family, _, _ := strings.Cut(typ, ".")
	doc, err := Load("events")
	if err != nil {
		return nil, err
	}
	ref := doc.Components.Schemas[eventData[family]]
	if ref == nil {
		return nil, &fileError{name: "events", err: fmt.Errorf("no schema for the data of %s", typ)}
	}
	return ref.Value, nil
}

// ValidateEvent checks e, in the form in which the webhook sends it, against
// the contract "events": the body, and the data against the schema of its
// type. A type that is not in the contract is an error. It does not check the
// headers of a call; ValidateRequest does.
func ValidateEvent(e adapter.Event) error {
	if len(bytes.TrimSpace(e.Data)) == 0 { // as the webhook does
		e.Data = json.RawMessage(`{}`)
	}
	body, err := json.Marshal(e)
	if err != nil {
		return err
	}
	r, err := http.NewRequest(http.MethodPost, "/", bytes.NewReader(body))
	if err != nil {
		return err
	}
	r.Header.Set("Content-Type", "application/json")
	in, err := input("events", r)
	if err != nil {
		return err
	}
	rb := in.Route.Operation.RequestBody.Value
	if err := openapi3filter.ValidateRequestBody(r.Context(), in, rb); err != nil {
		return withSchema(err, rb.Content.Get("application/json"))
	}
	data, err := EventDataSchema(e.Type)
	if err != nil {
		return err
	}
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		return err
	}
	// The pointer of an error must start at the body, so the schema does too.
	schema := &openapi3.Schema{Properties: openapi3.Schemas{"data": {Value: data}}}
	if err := schema.VisitJSON(v, openapi3.EnableJSONSchema2020(), openapi3.MultiErrors()); err != nil {
		return &bodyError{schema: schema, err: err}
	}
	return nil
}
