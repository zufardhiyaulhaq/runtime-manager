package adaptercheck

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	gatehttp "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/approval/http"
)

const (
	// gateTimeout is the limit of one call to a gate, as in internal/approval.
	gateTimeout = 10 * time.Second
	// maxGateBody is how much of an answer the gate reads.
	maxGateBody = 1 << 20
)

// pollInterval is the time between 2 polls of Wait. A test makes it shorter.
var pollInterval = 5 * time.Second

func checkApproval(ctx context.Context, c *checker) error {
	u, err := url.Parse(c.o.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("url must be an http or https URL with a host")
	}
	if !c.o.CreateTicket {
		return errors.New("approval needs --create-ticket: the check opens one test ticket in the service")
	}
	// The gate takes a URL with a user or a query, and its errors show them.
	base := strings.TrimRight((&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}).String(), "/")
	post, get := "POST "+base, "GET "+base+"/<ref>"
	gate := gatehttp.New(gatehttp.Options{Name: name, URL: c.o.URL, Token: c.o.Token, Client: c.client(gateTimeout)})

	id := randomUUID()
	ticket := adapter.ApprovalRequest{
		OperationID: id, Kind: "install", Cluster: name, Instance: name, Actor: name, ApprovalRef: name + "-" + strings.ReplaceAll(id, "-", ""),
		Summary: "test ticket from runtime-manager adapter-check, it changes nothing: approve or reject it",
	}
	request := func() (string, []string) {
		ref, err := gate.Request(ctx, ticket)
		reasons := c.gateAnswer(err, post, http.MethodPost, "/")
		if len(reasons) == 0 {
			reasons = noNUL("/ref", ref)
		}
		return ref, reasons
	}
	first, reasons := request()
	if !c.result("request", reasons) {
		c.skip("needs request", "same-ref", "status", "decision")
		return nil
	}
	second, reasons := request()
	if len(reasons) == 0 && second != first {
		reasons = []string{fmt.Sprintf("the same request got another ref: first %s, then %s", c.quote(first, 100), c.quote(second, 100))}
	}
	c.result("same-ref", reasons)

	status := func() (adapter.ApprovalState, []string) {
		d, err := gate.Status(ctx, first)
		reasons := c.gateAnswer(err, get, http.MethodGet, "/x")
		if len(reasons) == 0 {
			reasons = noNUL("/message", d.Message)
		}
		return d.State, reasons
	}
	state, reasons := status()
	switch {
	case !c.result("status", reasons):
		c.skip("needs status", "decision")
	case c.o.Wait <= 0:
		c.skip("--wait not set", "decision")
	default:
		c.result("decision", c.decision(ctx, state, status))
	}
	return nil
}

// decision polls status until a person decided, and then asks once more. state
// is the last one that status gave. A call that fails is not a mistake while
// the ticket waits, because the server asks again too.
func (c *checker) decision(ctx context.Context, state adapter.ApprovalState, status func() (adapter.ApprovalState, []string)) []string {
	end := time.Now().Add(c.o.Wait)
	var failure string // of the last call
	for state == adapter.ApprovalPending {
		left := time.Until(end)
		if left <= 0 {
			return []string{fmt.Sprintf("no decision within %s%s", c.o.Wait, failure)}
		}
		pause(ctx, min(left, pollInterval))
		now, reasons := status()
		switch {
		case ctx.Err() != nil:
			return []string{"the run was stopped before a decision"}
		case len(reasons) > 0:
			failure = "; the last call: " + strings.Join(reasons, ", ")
		default:
			state, failure = now, ""
		}
	}
	again, reasons := status()
	switch {
	case len(reasons) > 0:
		return []string{"after the decision: " + strings.Join(reasons, ", ")}
	case again != state:
		return []string{fmt.Sprintf("the state was %s, and the next call gave %s: a decision must stay", state, again)}
	}
	return nil
}

// gateAnswer gives what is wrong with the last answer of an approval gate. err
// is the error of the client, which can show a secret of the URL. So call
// names the call in its place. The path is one of the contract.
func (c *checker) gateAnswer(err error, call, method, path string) []string {
	switch c.status {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		// The gate of the server follows it.
		return []string{fmt.Sprintf("%s answered %d, a redirect: the service must answer itself, or the token and the ticket go to another address", call, c.status)}
	}
	switch {
	case c.status != 0 && c.status/100 != 2:
		return []string{fmt.Sprintf("%s answered %d", call, c.status)}
	case c.callErr != nil:
		return []string{call + ": " + c.callErr.Error()}
	}
	if lines, _ := c.schema(method, path); len(lines) > 0 {
		return lines
	}
	switch {
	case err == nil:
		return nil
	case len(c.body) >= maxGateBody:
		return []string{call + ": the answer is larger than 1 MiB"}
	}
	return []string{call + ": the answer is not valid JSON"}
}

// noNUL refuses a text that the database of the server refuses.
func noNUL(field, s string) []string {
	if strings.ContainsRune(s, 0) {
		return []string{field + ": it holds a NUL character, which runtime-manager cannot store"}
	}
	return nil
}
