package clusterlogin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/validate"
	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

// ErrServerTaken means another cluster name already has a record at the
// server. It is wrapped with that name; callers map it to 409.
var ErrServerTaken = errors.New("server already registered")

// ErrNameTaken means ArgoCD has a record with the cluster's name that
// runtime-manager cannot prove it made, where it would have to replace it (for
// an onboarding: at any server). Callers map it to 409.
var ErrNameTaken = errors.New("name already registered")

// TrimServer returns server without trailing '/'. ArgoCD stores a record's
// server this way, so every server we store, list or compare is trimmed too.
func TrimServer(server string) string { return strings.TrimRight(server, "/") }

// CheckURL refuses, with an *Error 409, to go on with ac when the url of its ArgoCD
// instance changed after ac was made: ac then talks to the old address, which can be
// another ArgoCD. It returns the instance, which cannot change until tx ends. It is
// the first lock of tx (see ShareArgoCDInstance).
func CheckURL(tx *store.Tx, ac *argocd.Client) (store.ArgoCDInstance, error) {
	inst := ac.Instance()
	now, err := tx.ShareArgoCDInstance(inst.Name)
	if err != nil {
		return now, err
	}
	if !now.SameURL(inst.URL) {
		return now, URLChanged(inst.Name)
	}
	return now, nil
}

// URLChanged is the *Error 409 of CheckURL.
func URLChanged(instance string) error {
	return fail(http.StatusConflict, "the url of ArgoCD instance %s changed during this call: send the call again", instance)
}

// CheckURLNow is CheckURL in its own transaction, for right before a push.
func CheckURLNow(ctx context.Context, st *store.Store, ac *argocd.Client) error {
	return st.InTx(ctx, func(tx *store.Tx) error {
		_, err := CheckURL(tx, ac)
		return err
	})
}

// ErrCleanup means the new record was saved, but old records with the same
// name could not all be removed. Push wraps every error that comes after a
// successful create with it.
var ErrCleanup = errors.New("new record saved; old records not cleaned")

// Push writes the record of cl, with login cfg at server, to ArgoCD and removes
// our other records with its name:
//
//  1. List the records at server. One with another name: ErrServerTaken. One
//     with the name that is not in mine: ErrNameTaken.
//  2. Add server to mine, and create the record: with upsert when ours is
//     there, a plain create when there is none. ArgoCD checks the server first;
//     if the create fails, the error is returned and nothing is deleted. But
//     when the answer to a plain create got lost and a list shows a record that
//     was not there before, Push goes on as after a create.
//  3. List the records named cl.Name and delete, by server, every one in mine
//     that is not at server. One that is not in mine stays as it is. A list
//     without the record that was just saved proves nothing about the others:
//     ErrCleanup, and nothing is deleted. Before each delete, Push looks if the
//     cluster is still the one of the push (Mine.Check). If not, a new cluster with
//     the name can use the record: ErrCleanup, and nothing more is deleted.
//
// server joins mine before the create is sent, so a record that ArgoCD saved is
// ours even when its answer, or this process, got lost. After a failed create it
// leaves mine again only when this call added it, and ArgoCD refused the create or a
// list shows no record there. ArgoCD can still save the record after that list. It
// then counts as the one of someone else, like every record that comes there later:
// it is reported and not deleted. A server that was in mine before stays: ArgoCD
// leaves a record out of a list when the token may not read it, so an empty list or
// a refusal is no proof that our record is gone. After a success, mine is server and what could
// not be deleted.
//
// The records of an adopted cluster are not ours: Push sends nothing and
// returns the error of CheckOwner.
//
// err is nil, or wraps ErrCleanup, when the new record was saved. left then
// says what is at other servers. Applications are never touched. server is
// trimmed first (TrimServer), as ArgoCD stores it.
func Push(ctx context.Context, c *argocd.Client, cl store.Cluster, server string, cfg api.ClusterConfig, mine *Mine) (left Left, err error) {
	if err := CheckOwner(cl); err != nil {
		return left, err
	}
	return push(ctx, c, api.Cluster{Name: cl.Name, Server: server, Config: cfg}, mine, &cl)
}

// Left is what a push that saved the new record found at other servers.
type Left struct {
	// Stale are the servers of our old records that could not be deleted.
	Stale []string
	// Foreign are the servers of records with the cluster's name that are not
	// ours. They were not touched.
	Foreign []string
}

// LastError is the cluster's last_error after a push that saved the new record
// of name and returned l and err, or "" when all is well. What we could not
// clean goes first: only another push ends it.
func (l Left) LastError(name string, err error) string {
	return JoinRecordMessages(LeftoverMessage(l.Stale, err), ForeignMessage(name, l.Foreign))
}

// ErrSave means Mine.Save or Mine.Check failed. The database is the problem, or the
// cluster is not the one of the push any more. ArgoCD is not the problem.
var ErrSave = errors.New("save the servers of our ArgoCD records")

// Mine is what runtime-manager knows about its own ArgoCD records of a cluster.
type Mine struct {
	// Servers are the servers at which it made, or may have made, a record. A
	// record with the cluster's name at any other server is someone else's.
	Servers []string
	// Save stores a new value of Servers. CheckNew, PushNew and Push call it
	// when Servers changes, and before the create is sent. It refuses when the
	// cluster is not the one of the push any more.
	Save func(servers []string) error
	// Check refuses when the cluster is not the one of the push any more. Push calls
	// it before each delete, and a rotation before it deletes the old tokens. It only reads the row, so it does not wait for a lock.
	Check func() error
}

// RowTimeout bounds a write of a cluster row that must not get lost, because
// ArgoCD has the change already or gets it next. The reconciler holds the row
// while ArgoCD works on an Application of the cluster, up to
// argocd.TargetTimeout, so the write has to wait longer than that.
const RowTimeout = argocd.TargetTimeout + 15*time.Second

// MineOf is what the row cl says about its ArgoCD records. The servers of an
// OFFBOARDED cluster prove nothing: its next life starts with none.
//
// Each Save has its own deadline: the push may have used up the one of the call,
// and the write after it decides whether a retry knows its own record.
func MineOf(ctx context.Context, st *store.Store, cl store.Cluster) *Mine {
	m := &Mine{Save: func(servers []string) error {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), RowTimeout)
		defer cancel()
		return st.SetRecordServers(ctx, cl, servers)
	}, Check: func() error {
		cur, err := st.GetCluster(ctx, cl.Name)
		if err == nil && !cur.SameLife(cl) {
			err = fmt.Errorf("cluster %s was removed or onboarded again", cl.Name)
		}
		return err
	}}
	if cl.State != store.ClusterOffboarded {
		m.Servers = cl.RecordServers
	}
	return m
}

// MineOfOnboarding is MineOf for an onboarding that works with ac. A change of the
// url of the ArgoCD instance empties the list of an unfinished onboarding, because
// its records are in the old ArgoCD. So Save refuses, with the error of CheckURL,
// once the url is another one than that of ac: the list would come back, and count
// as proof in the new ArgoCD. cl must be from the time when the instance had the url
// of ac.
func MineOfOnboarding(ctx context.Context, st *store.Store, ac *argocd.Client, cl store.Cluster) *Mine {
	m := MineOf(ctx, st, cl)
	m.Save = func(servers []string) error {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), RowTimeout)
		defer cancel()
		return st.InTx(ctx, func(tx *store.Tx) error {
			if _, err := CheckURL(tx, ac); err != nil {
				return err
			}
			return tx.SetRecordServers(cl, servers)
		})
	}
	return m
}

func (m *Mine) has(server string) bool { return slices.Contains(m.Servers, TrimServer(server)) }

func (m *Mine) set(servers []string) error {
	if slices.Equal(servers, m.Servers) {
		return nil
	}
	if err := m.Save(servers); err != nil {
		return fmt.Errorf("%w: %w", ErrSave, err)
	}
	m.Servers = servers
	return nil
}

// without returns m.Servers with server left out. It never changes m.Servers.
func (m *Mine) without(server string) []string {
	return slices.DeleteFunc(slices.Clone(m.Servers), func(s string) bool { return s == server })
}

// CheckNew refuses an onboarding of name at server that would touch a record
// that is not in mine. A record named name gives ErrNameTaken, also when it is
// at server; a record of another name at server gives ErrServerTaken. It
// writes nothing to ArgoCD.
//
// The list that shows such a record also shows which of our own records are
// really there. On a refusal, the servers without one leave mine, so an
// onboarding that has no record left does not block an adopt.
func CheckNew(ctx context.Context, c *argocd.Client, name, server string, mine *Mine) error {
	server = TrimServer(server)
	recs, err := c.ListClusters(ctx, "", "")
	if err != nil {
		return err
	}
	var there []string // our records that exist
	foreign, other := "", ""
	for _, r := range recs {
		switch {
		case r.Name == name && mine.has(r.Server):
			there = append(there, TrimServer(r.Server))
		case r.Name == name && foreign == "":
			foreign = r.Server
		case r.Name != name && TrimServer(r.Server) == server:
			other = r.Name
		}
	}
	if foreign == "" && other == "" {
		return nil
	}
	left := slices.DeleteFunc(slices.Clone(mine.Servers), func(s string) bool { return !slices.Contains(there, s) })
	if err := mine.set(left); err != nil {
		return err
	}
	if foreign != "" {
		return nameTaken(name, foreign, there)
	}
	return serverTaken(other)
}

// nameTaken says what to do about the record of name at server. there are our
// own records of name: an adopt cannot work while one exists.
func nameTaken(name, server string, there []string) error {
	if len(there) > 0 {
		return fmt.Errorf("%w: ArgoCD has a record named %s at %s that runtime-manager cannot prove it made, and one from this onboarding at %s: delete one of them in ArgoCD, then send the onboard call again", ErrNameTaken, name, validate.ShownURL(server), ShownServers(there))
	}
	return fmt.Errorf("%w: ArgoCD already has a record named %s at %s, and onboarding does not replace or delete a record it cannot prove it made: adopt it with POST /v1/clusters/%s:adopt, or delete it in ArgoCD first", ErrNameTaken, name, validate.ShownURL(server), name)
}

func serverTaken(name string) error { return fmt.Errorf("%w as %s", ErrServerTaken, name) }

// PushNew is Push for onboarding. It makes the checks of CheckNew first, so a
// record of someone else with the name, at any server, stops it. One that was
// made after that check is not reported: the reconciler finds it.
//
// mine is always saved before the create is sent, also when next.Server is in it from
// an earlier try. So a call that lost the cluster lock before that sends no create.
func PushNew(ctx context.Context, c *argocd.Client, next api.Cluster, mine *Mine) error {
	if err := CheckNew(ctx, c, next.Name, next.Server, mine); err != nil {
		return err
	}
	if mine.has(next.Server) {
		if err := mine.Save(mine.Servers); err != nil {
			return fmt.Errorf("%w: %w", ErrSave, err)
		}
	}
	_, err := push(ctx, c, next, mine, nil)
	return err
}

// errNotListed is the error of listWith when the list works and does not show the
// record.
var errNotListed = errors.New("is not in the list: check that the ArgoCD token may read clusters")

// listWith lists the records named next.Name right after next was saved. A list
// that does not show next is an error: it is not complete. ArgoCD can have more
// than one API server, and another one can see a new record a moment later, so
// it lists up to 3 times.
func listWith(ctx context.Context, c *argocd.Client, next api.Cluster) ([]api.Cluster, error) {
	for try := 1; ; try++ {
		recs, err := c.ListClusters(ctx, next.Name, "")
		if err != nil || hasRecord(recs, next) {
			return recs, err
		}
		if try == 3 {
			return nil, fmt.Errorf("the new record at %s %w", validate.ShownURL(next.Server), errNotListed)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}

func hasRecord(recs []api.Cluster, next api.Cluster) bool {
	return slices.ContainsFunc(recs, func(r api.Cluster) bool { return r.Name == next.Name && TrimServer(r.Server) == next.Server })
}

// noRecord reports whether the list shows no record of next. It is proof only
// for a server that the running call added to mine: a list can leave out a
// record that the token may not read. A list that fails shows nothing.
func noRecord(ctx context.Context, c *argocd.Client, next api.Cluster) bool {
	at, err := c.ListClusters(ctx, "", next.Server)
	return err == nil && !hasRecord(at, next)
}

// push is Push without the check of the origin. ready is the cluster, or nil for
// an onboarding.
func push(ctx context.Context, c *argocd.Client, next api.Cluster, mine *Mine, ready *store.Cluster) (left Left, err error) {
	next.Server = TrimServer(next.Server)
	at, err := c.ListClusters(ctx, "", next.Server)
	if err != nil {
		return left, err
	}
	known, upsert := mine.has(next.Server), false
	for _, r := range at {
		if r.Name != next.Name {
			return left, serverTaken(r.Name)
		}
		if !known && ready != nil && TrimServer(ready.Endpoint.Server) == next.Server {
			return left, fmt.Errorf("%w: runtime-manager cannot prove that it made the ArgoCD record of cluster %s at %s, the cluster's own server, so it does not change it; keep the record: an older build can cause this, and docs/upgrading.md has the repair (record_servers)", ErrNameTaken, r.Name, validate.ShownURL(r.Server))
		}
		if !known {
			return left, fmt.Errorf("%w: ArgoCD has a record named %s at %s, and runtime-manager cannot prove that it made it: delete it in ArgoCD, then try again", ErrNameTaken, r.Name, validate.ShownURL(r.Server))
		}
		upsert = true
	}
	if !known {
		if err := mine.set(append(slices.Clone(mine.Servers), next.Server)); err != nil {
			return left, err
		}
	}
	var named []api.Cluster // the records with the name, once next is one of them
	if _, err := c.CreateCluster(ctx, next, upsert); err != nil {
		var ae *argocd.Error
		own := errors.As(err, &ae) && ae.Own()
		// A refused plain create: ArgoCD made no record.
		refused := !upsert && own && ae.Refused()
		noneThere := false // a list shows no record of next
		switch {
		case refused:
		case ready == nil || own && errors.Is(err, argocd.ErrTargetUnreachable):
			// An onboarding is sent again. And ArgoCD saves nothing when it cannot
			// reach the server.
			noneThere = !known && noRecord(ctx, c, next)
		case !upsert:
			// The answer got lost, or it does not say what ArgoCD saved. The list
			// before the create showed no record at the server. So we take one that
			// is there now for ours. Someone else could have made it in between, with
			// the same name at the same server: that window is accepted. After an
			// upsert a list tells nothing: the record can still have the old login.
			recs, lerr := listWith(ctx, c, next)
			if lerr == nil {
				named = recs
			}
			noneThere = errors.Is(lerr, errNotListed)
		}
		if named == nil {
			gone := refused || noneThere
			if known {
				// The list showed no record and ArgoCD made none, so an onboarding
				// forgets the one of an earlier try: one that is there now is
				// someone else's. But not when the token is the problem. A READY
				// cluster never forgets.
				gone = ready == nil && refused && !ae.NoAccess()
			}
			if gone {
				err = errors.Join(err, mine.set(mine.without(next.Server)))
			}
			return left, err
		}
	}
	if named == nil {
		if named, err = listWith(ctx, c, next); err != nil {
			// All of mine may still be there.
			return left, fmt.Errorf("%w: list records named %s: %w", ErrCleanup, next.Name, err)
		}
	}
	left.Foreign = Foreign(named, next.Name, mine.Servers)
	for _, r := range named {
		// Check the name here too: never trust a list filter alone,
		// or a list that ignored it would delete other clusters' records.
		if r.Name != next.Name || TrimServer(r.Server) == next.Server || !mine.has(r.Server) {
			continue
		}
		if cerr := mine.Check(); cerr != nil {
			return left, fmt.Errorf("%w: %w: %w", ErrCleanup, ErrSave, cerr)
		}
		derr := DeleteRecord(ctx, c, r.Server)
		if derr == nil {
			continue
		}
		left.Stale = append(left.Stale, r.Server)
		if err == nil {
			err = fmt.Errorf("%w: delete record at %s: %w", ErrCleanup, validate.ShownURL(r.Server), derr)
		}
	}
	after := []string{next.Server}
	for _, s := range left.Stale {
		after = append(after, TrimServer(s))
	}
	// When this save fails, mine stays larger than needed, which is safe.
	if serr := mine.set(after); serr != nil {
		err = errors.Join(err, fmt.Errorf("%w: %w", ErrCleanup, serr))
	}
	return left, err
}

// Foreign returns the servers of the records in recs that are named name and
// are at none of the servers in ours (no trailing '/'), sorted: the same records
// give the same text.
func Foreign(recs []api.Cluster, name string, ours []string) []string {
	var out []string
	for _, r := range recs {
		if r.Name == name && !slices.Contains(ours, TrimServer(r.Server)) {
			out = append(out, r.Server)
		}
	}
	slices.Sort(out)
	return out
}

// DeleteRecord deletes the record at server. The status of a failed delete
// does not tell whether the record is gone: real ArgoCD answers 403 for a
// record that is already gone, and 404 for a path its gateway cannot route.
// So after any error the server is listed again, and the record counts as
// deleted only when it is no longer listed.
//
// When the list still shows it, ArgoCD works and only this delete does not. The
// error then has the text of the delete's error, but wraps nothing: its kind would
// say that ArgoCD is down, or that the record is gone. When the list fails too, the
// error wraps both.
func DeleteRecord(ctx context.Context, c *argocd.Client, server string) error {
	derr := c.DeleteClusterByServer(ctx, server)
	if derr == nil {
		return nil
	}
	recs, err := c.ListClusters(ctx, "", server)
	if err != nil {
		return errors.Join(derr, err)
	}
	for _, r := range recs {
		if r.Server == server {
			return errors.New(derr.Error() + proxyHint(derr))
		}
	}
	return nil
}

// proxyHint says what to do when something in front of ArgoCD refused the delete of
// a record. That path is the only one with a server in it, and so with "%2F": some
// proxies refuse it, or change it.
func proxyHint(err error) string {
	var ae *argocd.Error
	if !errors.As(err, &ae) || ae.Own() || errors.Is(err, argocd.ErrTimeout) {
		return ""
	}
	return "; a proxy in front of ArgoCD may refuse an encoded slash (%2F) in a path: allow %2F in paths there, or delete the record in ArgoCD by hand"
}

// ShownServers lists servers for a message, each as validate.ShownURL shows it.
func ShownServers(servers []string) string {
	out := make([]string, len(servers))
	for i, s := range servers {
		out[i] = validate.ShownURL(s)
	}
	return strings.Join(out, ", ")
}

// approvalNote follows a text that tells the user to send an endpoint change.
const approvalNote = " (an endpoint change that needs an approval does it only after the approval)"

// Unused are the servers, sorted, at which runtime-manager made or may have made a
// record of a cluster that the cluster does not use. A move whose answer got lost, or
// a crash, leaves them.
type Unused struct {
	Records  []string // ArgoCD has a record of the cluster there
	Reserved []string // ArgoCD shows none there
	// OwnThere says that ArgoCD has a record at the cluster's own server, and
	// OwnListed that record_servers has this server.
	OwnThere, OwnListed bool
}

// FindUnused compares recs with ours, the record_servers of cluster name, whose own
// server is own (no trailing '/').
func FindUnused(recs []api.Cluster, name, own string, ours []string) Unused {
	var u Unused
	there := map[string]bool{}
	for _, r := range recs {
		if r.Name == name {
			there[TrimServer(r.Server)] = true
		}
	}
	u.OwnThere, u.OwnListed = there[own], slices.Contains(ours, own)
	for _, s := range ours {
		switch {
		case s == own:
		case there[s]:
			u.Records = append(u.Records, s)
		default:
			u.Reserved = append(u.Reserved, s)
		}
	}
	slices.Sort(u.Records)
	slices.Sort(u.Reserved)
	return u
}

// Any reports whether there is such a server.
func (u Unused) Any() bool { return len(u.Records)+len(u.Reserved) > 0 }

// Message is the last_error of cluster name about u, or "". rotates says that the
// login of the cluster is changed with :rotate-token, and not with PUT argocd-auth.
// Each call that the text names ends in a Push. When that works, our records at the
// other servers are deleted and only the server of the cluster stays in
// record_servers.
//
// A Push at the own server is refused when ArgoCD has a record there that
// record_servers does not have, as after a move by an older build. Then the text
// names no call, only the repair.
func (u Unused) Message(name, own string, rotates bool) string {
	own = validate.ShownURL(own)
	login := "send the login again with PUT argocd-auth"
	if rotates {
		login = "rotate the token"
	}
	if u.Any() && u.OwnThere && !u.OwnListed {
		servers := slices.Sorted(slices.Values(slices.Concat(u.Records, u.Reserved)))
		second := ""
		if len(u.Records) > 0 {
			second = fmt.Sprintf("; ArgoCD also has a record named %s at %s, and it can refuse Applications of the cluster until only one is left", name, ShownServers(u.Records))
		}
		return fmt.Sprintf("%sthe list of servers where runtime-manager made ArgoCD records of %s (record_servers) has %s and not %s, the current server of the cluster, so runtime-manager cannot prove that it made the record there; an older build can cause this; no other cluster can use %s until the list is correct%s; docs/upgrading.md has the repair (record_servers)",
			store.RecordErrorPrefix, name, ShownServers(servers), own, ShownServers(servers), second)
	}
	records, reserved := "", ""
	if len(u.Records) > 0 {
		what := fmt.Sprintf("there are %d records named %s in ArgoCD, at %s and %s; ArgoCD can refuse Applications of the cluster until only one is left",
			len(u.Records)+1, name, own, ShownServers(u.Records))
		if !u.OwnThere {
			what = fmt.Sprintf("ArgoCD shows a record named %s at %s and none at %s, the server of the cluster", name, ShownServers(u.Records), own)
		}
		records = fmt.Sprintf("%s%s; send the endpoint change again (PATCH argocd-endpoint), or %s to stay at %s: each of them deletes the record that is not used%s",
			store.RecordErrorPrefix, what, login, own, approvalNote)
	}
	if len(u.Reserved) > 0 {
		hidden := ""
		if !u.OwnThere { // the list does not show the record in use either
			hidden = ", or the ArgoCD token may not read it"
		}
		reserved = fmt.Sprintf("%san endpoint change to %s did not finish, and ArgoCD shows no record there%s; the server stays reserved for this cluster, because ArgoCD can still save a record there; to free it, send PATCH argocd-endpoint (an empty argocd_endpoint is fine), or %s%s",
			store.RecordErrorPrefix, ShownServers(u.Reserved), hidden, login, approvalNote)
	}
	return JoinRecordMessages(records, reserved)
}

// JoinRecordMessages makes one last_error of a and b, which can be "". The prefix
// RecordErrorPrefix of b goes when a is there.
func JoinRecordMessages(a, b string) string {
	if a != "" && b != "" {
		return a + "; " + strings.TrimPrefix(b, store.RecordErrorPrefix)
	}
	return a + b
}

// ForeignMessage is the last_error of cluster name when records of someone else
// with that name are at servers, or "" when there is none. The next push, or the
// hourly check of the reconciler, ends it.
func ForeignMessage(name string, servers []string) string {
	if len(servers) == 0 {
		return ""
	}
	return fmt.Sprintf("%sanother ArgoCD record named %s is at %s; runtime-manager cannot prove that it made it, so it leaves it there; Applications that use the name can fail until one of them is gone; if nobody else uses that record, for example because an endpoint change that failed made it, delete it in ArgoCD by its server",
		store.RecordErrorPrefix, name, ShownServers(servers))
}

// LeftoverMessage is the cluster's last_error after a Push that saved the new
// record but left old records of ours with the same name. It is empty
// when nothing was left. Callers keep it on the cluster until a later push
// cleans up.
func LeftoverMessage(stale []string, err error) string {
	const remedy = "; PATCH argocd-endpoint (an empty argocd_endpoint is fine) to delete it" + approvalNote
	switch {
	case len(stale) > 0:
		return fmt.Sprintf("new endpoint is live; old record at %s was not deleted; Applications report a duplicate name until it is gone", ShownServers(stale)) + remedy
	case errors.Is(err, ErrCleanup):
		return fmt.Sprintf("new record is live; old records could not be checked: %v; Applications may report a duplicate name", err) + remedy
	}
	return ""
}
