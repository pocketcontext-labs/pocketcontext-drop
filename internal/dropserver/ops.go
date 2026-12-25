package dropserver

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"
	sqlite3 "github.com/mattn/go-sqlite3"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

// The operation framework: POST /api/drop/op dispatches one registered
// operation by name. Account operations go through it, from the reader, the
// CLI and (M6) the MCP tool drop_write, so roles and ownership are checked in
// one place:
//
//  1. The caller is a users account with a valid token, not suspended (401,
//     403 otherwise; node tokens get 403).
//  2. The operation exists (400 unknown_op) and the caller's role may call it
//     (403 forbidden; admins may call every operation).
//  3. The input decodes into the operation's input type with unknown fields
//     refused (400 invalid_input).
//  4. A read operation runs on the app. Any other runs in one transaction,
//     which also writes exactly one events row (Ctx.Event) and, with an
//     idempotency key, the replay record.
//
// Register an operation with register in an init function, after adding its
// Spec to internal/dropapi; TestEveryOperationHasAHandler keeps them equal.

// Ctx is one operation call.
type Ctx struct {
	// App is the transaction of a mutating operation, or the app for a read.
	// Use it for every query and save so the operation stays atomic.
	App core.App
	// Auth is the caller's users record, loaded for this request.
	Auth *core.Record
	// Admin is true for role admin (and always for the owner); Owner for the
	// instance owner (Runtime.IsOwner).
	Admin, Owner bool
	// Request is the HTTP request, for reading only.
	Request         *http.Request
	Spec            dropapi.Spec
	creditKey       string
	event           *Event
	deleteParameter string               // parameter queued for cleanup after commit
	deleteBackup    *backupPurgeTarget   // backup queued for purge after commit
	metricsFilter   *metricsFilterAction // per-app metrics filter to apply after commit
	// answerAfterReplica holds the answer and the after-commit effects until
	// the control-plane replica has the commit (AnswerAfterReplica).
	answerAfterReplica bool
	afterCommit        func(core.App) // in-memory effect of a committed change (platform credentials)
	onRollback         func(core.App) // best-effort side effect after a rolled-back op (e.g. capacity incident)
	pre                any            // pre-transaction result prepared outside the SQLite write lock
	IdempotencyKey     string         // optional top-level idempotency key for Standalone ops
	idempKeys          *sync.Map      // shared in-flight idempotency lock map for Standalone ops
	replayed           bool           // set by a Standalone op that replayed an idempotent result
}

// Event is the events row an operation writes. Action defaults to the
// operation name. Detail must never hold a secret value; it is at most 8 KiB
// of JSON.
type Event struct {
	Action      string
	App         string
	SubjectUser string
	Detail      map[string]any
}

// Event sets the events row this operation writes when it succeeds. Calling
// it again replaces the earlier row; not calling it writes {action: op}.
func (c *Ctx) Event(e Event) { c.event = &e }

// OnRollback registers a best-effort callback executed on the root app if this
// mutating operation's transaction rolls back (for example, recording a
// fleet_no_capacity platform incident after a 409 no_capacity refusal).
func (c *Ctx) OnRollback(fn func(core.App)) {
	if fn == nil {
		return
	}
	prev := c.onRollback
	c.onRollback = func(app core.App) {
		if prev != nil {
			prev(app)
		}
		fn(app)
	}
}

// handler runs one operation with its decoded input (a pointer to the spec's
// input type) and returns the result to encode.
type handler func(c *Ctx, input any) (any, error)

var (
	handlers    = map[string]handler{}
	preHandlers = map[string]handler{}
)

// register adds the handler of an operation whose Spec exists in dropapi
// with input type In. It panics on a mismatch, at start.
func register[In any](name string, run func(c *Ctx, in *In) (any, error)) {
	spec, ok := dropapi.Lookup(name)
	if !ok {
		panic("dropserver: no dropapi spec for operation " + name)
	}
	if reflect.TypeOf(spec.Input) != reflect.TypeOf((*In)(nil)) {
		panic(fmt.Sprintf("dropserver: operation %s takes %T", name, spec.Input))
	}
	if _, dup := handlers[name]; dup {
		panic("dropserver: operation registered twice: " + name)
	}
	handlers[name] = func(c *Ctx, input any) (any, error) { return run(c, input.(*In)) }
}

// registerPre registers a pre-transaction hook for a mutating operation that
// runs slow external I/O (S3, SSM, KMS, encryption) outside SQLite's write lock.
func registerPre[In any](name string, run func(c *Ctx, in *In) (any, error)) {
	spec, ok := dropapi.Lookup(name)
	if !ok {
		panic("dropserver: no dropapi spec for pre-handler " + name)
	}
	if reflect.TypeOf(spec.Input) != reflect.TypeOf((*In)(nil)) {
		panic(fmt.Sprintf("dropserver: pre-handler %s takes %T", name, spec.Input))
	}
	if _, dup := preHandlers[name]; dup {
		panic("dropserver: pre-handler registered twice: " + name)
	}
	preHandlers[name] = func(c *Ctx, input any) (any, error) { return run(c, input.(*In)) }
}

// registerOpRoutes adds POST /api/drop/op and GET /api/drop/me.
func registerOpRoutes(e *core.ServeEvent) {
	var keys sync.Map // In-flight idempotency keys, shared only by requests for that same key.
	e.Router.POST(dropapi.Route, func(re *core.RequestEvent) error {
		return serveOp(re, &keys)
	})
	e.Router.GET(dropapi.MeRoute, func(re *core.RequestEvent) error {
		c, err := caller(re)
		if err != nil {
			return writeError(re, err)
		}
		out, err := me(c)
		if err != nil {
			return writeError(re, err)
		}
		return re.JSON(http.StatusOK, out)
	})
}

// caller checks the request's account and builds the call context.
func caller(re *core.RequestEvent) (*Ctx, error) {
	if re.Auth == nil {
		return nil, &dropapi.Error{Status: http.StatusUnauthorized, Code: dropapi.CodeUnauthenticated, Message: "Sign in first."}
	}
	if re.Auth.Collection().Name != "users" {
		return nil, Forbidden("Only Drop accounts can use operations.")
	}
	return accountContext(re.App, re.Auth, re.Request)
}

func accountContext(app core.App, account *core.Record, request *http.Request) (*Ctx, error) {
	if account.GetBool("suspended") {
		return nil, &dropapi.Error{Status: http.StatusForbidden, Code: dropapi.CodeSuspended, Message: "This account is suspended."}
	}
	owner := isOwner(app, account)
	return &Ctx{
		App: app, Auth: account, Request: request, Owner: owner,
		Admin: owner || account.GetString("role") == string(dropapi.RoleAdmin),
	}, nil
}

func (c *Ctx) checkRole(spec dropapi.Spec) error {
	role := dropapi.Role(c.Auth.GetString("role"))
	if c.Admin {
		role = dropapi.RoleAdmin
	}
	if !spec.Allows(role) {
		return Forbidden("This operation needs a " + string(spec.Role) + " account.")
	}
	if c.Admin && !c.Owner && isEnterpriseDemoEnabled(c.App) && dropapi.DemoAdminBlockedOp(spec.Name) {
		return Forbidden("This infrastructure operation is restricted to the instance owner in Enterprise Demo mode.")
	}
	return nil
}

// authorizeOp reloads the account after the request body has arrived. For writes
// the lookup and all protected effects share the same database transaction.
func authorizeOp(app core.App, re *core.RequestEvent, spec dropapi.Spec) (*Ctx, error) {
	account, err := app.FindRecordById("users", re.Auth.Id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if account == nil || account.TokenKey() != re.Auth.TokenKey() {
		return nil, &dropapi.Error{Status: http.StatusUnauthorized, Code: dropapi.CodeUnauthenticated, Message: "Sign in first."}
	}
	c, err := accountContext(app, account, re.Request)
	if err != nil {
		return nil, err
	}
	if err := c.checkRole(spec); err != nil {
		return nil, err
	}
	c.Spec = spec
	return c, nil
}

// slowOperation is the duration above which an operation is logged.
const slowOperation = 500 * time.Millisecond

func serveOp(re *core.RequestEvent, keys *sync.Map) error {
	c, err := caller(re)
	if err != nil {
		if c != nil && c.onRollback != nil {
			c.onRollback(re.App)
		}
		return writeError(re, err)
	}
	body, err := io.ReadAll(http.MaxBytesReader(re.Response, re.Request.Body, dropapi.MaxRequestBytes))
	if err != nil {
		return writeError(re, &dropapi.Error{Status: http.StatusRequestEntityTooLarge, Code: dropapi.CodeInvalidRequest, Message: "The request is too large."})
	}
	var req dropapi.Request
	if err := decodeStrict(body, &req); err != nil {
		return writeError(re, &dropapi.Error{Status: http.StatusBadRequest, Code: dropapi.CodeInvalidRequest, Message: "The body must be {op, input, idempotency_key}."})
	}
	spec, ok := dropapi.Lookup(req.Op)
	run := handlers[req.Op]
	if !ok || run == nil {
		return writeError(re, &dropapi.Error{Status: http.StatusBadRequest, Code: dropapi.CodeUnknownOp, Message: "Unknown operation.", Data: map[string]any{"op": req.Op}})
	}
	if err := c.checkRole(spec); err != nil {
		return writeError(re, err)
	}
	// Slow operations name themselves in the server log (metadata only).
	started := time.Now()
	defer func() {
		if took := time.Since(started); took > slowOperation {
			re.App.Logger().Warn("Drop slow operation", "op", spec.Name, "ms", took.Milliseconds())
		}
	}()
	input := reflect.New(reflect.TypeOf(spec.Input).Elem()).Interface()
	raw := bytes.TrimSpace(req.Input)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		raw = []byte("{}")
	}
	if raw[0] != '{' || decodeStrict(raw, input) != nil {
		return writeError(re, &dropapi.Error{Status: http.StatusBadRequest, Code: dropapi.CodeInvalidInput, Message: "The input does not match the operation.", Data: map[string]any{"op": req.Op}})
	}
	// A standalone operation makes its own transactions and writes its own
	// event (Spec.Standalone); like a read it ignores idempotency keys.
	if spec.Read || spec.Standalone {
		c, err := authorizeOp(re.App, re, spec)
		if err != nil {
			return writeError(re, err)
		}
		if spec.Standalone {
			c.IdempotencyKey = req.IdempotencyKey
			c.idempKeys = keys
		}
		result, err := run(c, input)
		if err != nil {
			return writeError(re, err)
		}
		return writeResult(re, result, c.replayed)
	}
	var key *opKey
	// An input holding a secret value is never hashed or stored: its key is
	// ignored, like a read operation's.
	if req.IdempotencyKey != "" && !spec.SecretInput {
		if !dropapi.IdempotencyKeyPattern.MatchString(req.IdempotencyKey) {
			return writeError(re, &dropapi.Error{Status: http.StatusBadRequest, Code: dropapi.CodeInvalidIdempotencyKey, Message: "An idempotency key is 1-128 letters, digits, '.', '_', ':' or '-'."})
		}
		canonical, err := json.Marshal(input)
		if err != nil {
			return writeError(re, err)
		}
		key = newOpKey(c.Auth.Id, req.IdempotencyKey, spec.Name, canonical)
		unlock, err := key.lock(re.Request.Context(), keys)
		if err != nil {
			return writeError(re, err)
		}
		defer unlock()
	}
	var encoded json.RawMessage
	replayed := false
	var preVal any
	if pre := preHandlers[req.Op]; pre != nil {
		// Skip slow external work if an idempotent replay already exists.
		skipPre := false
		if key != nil {
			if stored, found, err := key.lookup(re.App); err == nil && found {
				encoded, replayed, skipPre = stored, true, true
			}
		}
		if !skipPre {
			preCtx, err := authorizeOp(re.App, re, spec)
			if err != nil {
				return writeError(re, err)
			}
			preVal, err = pre(preCtx, input)
			if err != nil {
				return writeError(re, err)
			}
			if closer, ok := preVal.(interface{ Close() }); ok {
				defer closer.Close()
			}
		}
	}
	err = re.App.RunInTransaction(func(tx core.App) error {
		var err error
		c, err = authorizeOp(tx, re, spec)
		if err != nil {
			return err
		}
		c.pre = preVal
		if key != nil {
			c.creditKey = key.keyHash
			stored, found, err := key.lookup(tx)
			if err != nil || found {
				encoded, replayed = stored, found
				return err
			}
		}
		result, err := run(c, input)
		if err != nil {
			return err
		}
		// Every change that alters a node's desired document bumps its
		// desired_seq in the same transaction (seq.go).
		if err := syncDesiredSeqs(tx); err != nil {
			return err
		}
		if encoded, err = json.Marshal(result); err != nil {
			return err
		}
		e := Event{Action: spec.Name}
		if c.event != nil {
			e = *c.event
			if e.Action == "" {
				e.Action = spec.Name
			}
		}
		if err := WriteEvent(tx, EventRecord{Actor: c.Auth.Id, App: e.App, SubjectUser: e.SubjectUser, Action: e.Action, Detail: e.Detail}); err != nil {
			return err
		}
		if key != nil {
			return key.store(tx, encoded, !spec.OnceResult)
		}
		return nil
	})
	if err != nil {
		if c != nil && c.onRollback != nil {
			c.onRollback(re.App)
		}
		return writeError(re, err)
	}
	if c.afterCommit != nil && !replayed {
		c.afterCommit(re.App)
	}
	// After the commit, outside the transaction: a replayed answer may come
	// from a commit the replica does not hold yet either.
	if c.answerAfterReplica || replayed {
		if err := awaitReplica(re.Request.Context(), re.App, spec.Name); err != nil {
			return writeError(re, err) // a queued secret deletion stays for runSecretCleanup
		}
	}
	if c.deleteParameter != "" {
		_ = finishSecretDeletion(re.Request.Context(), re.App, c.deleteParameter) // queued for retry on failure
	}
	if c.deleteBackup != nil && !replayed {
		finishBackupPurge(re.Request.Context(), re.App, *c.deleteBackup) // queued for retry by maintenance on failure
	}
	if c.metricsFilter != nil {
		applyMetricsFilter(re.Request.Context(), re.App, c.Auth.Id, *c.metricsFilter) // best effort; the collector reconciles
	}
	if !replayed {
		nudgeDNS(re.App) // a placement, move, archive or deletion shows in DNS now, not at the next sync
	}
	return writeResult(re, encoded, replayed)
}

// decodeStrict decodes exactly one JSON value with unknown fields refused.
func decodeStrict(data []byte, into any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(into); err != nil {
		return err
	}
	if d.More() {
		return errors.New("trailing data")
	}
	var extra json.RawMessage
	if err := d.Decode(&extra); err != io.EOF {
		return errors.New("trailing data")
	}
	return nil
}

func writeResult(re *core.RequestEvent, result any, replayed bool) error {
	raw, ok := result.(json.RawMessage)
	if !ok {
		var err error
		if raw, err = json.Marshal(result); err != nil {
			return writeError(re, err)
		}
	}
	re.Response.Header().Set("Cache-Control", "no-store")
	return re.JSON(http.StatusOK, dropapi.Response{Result: raw, Replayed: replayed})
}

// isSQLiteBusyError reports whether err is a transient SQLite lock/busy failure
// (including SQLITE_BUSY, SQLITE_LOCKED, and SQLITE_BUSY_SNAPSHOT).
func isSQLiteBusyError(err error) bool {
	if err == nil {
		return false
	}
	var se sqlite3.Error
	if errors.As(err, &se) && (se.Code == sqlite3.ErrBusy || se.Code == sqlite3.ErrLocked) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "database is locked") ||
		strings.Contains(msg, "database table is locked") ||
		strings.Contains(msg, "table is locked")
}

// internalErrorKind maps an unexpected server error to a fixed, non-sensitive
// diagnostic label safe to store in op_internal incident details.
func internalErrorKind(err error) string {
	switch {
	case err == nil:
		return "internal"
	case isSQLiteBusyError(err):
		return "sqlite_busy"
	case errors.Is(err, sql.ErrNoRows):
		return "sql_no_rows"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	default:
		return "internal"
	}
}

// writeError answers a *dropapi.Error as is and anything else as a 500 whose
// details stay in the server log (never the input, which may hold a secret).
func writeError(re *core.RequestEvent, err error) error {
	var e *dropapi.Error
	if !errors.As(err, &e) {
		reqID := "req_" + security.RandomStringWithAlphabet(12, "abcdefghijklmnopqrstuvwxyz0123456789")
		kind := internalErrorKind(err)
		re.App.Logger().Error("Drop operation failed", "request_id", reqID, "path", re.Request.URL.Path, "error_kind", kind, "error", err.Error())
		recordIncident(re.App, incidentInput{
			DedupKey: "op_internal:" + re.Request.URL.Path,
			Kind:     "op_internal",
			Severity: dropapi.IncidentSeverityCritical,
			Summary:  "Internal server error on " + re.Request.URL.Path,
			Detail:   map[string]any{"request_id": reqID, "path": re.Request.URL.Path, "error_kind": kind},
		})
		e = &dropapi.Error{
			Status:  http.StatusInternalServerError,
			Code:    dropapi.CodeInternal,
			Message: "Something went wrong. Please retry.",
			Data:    map[string]any{"request_id": reqID},
		}
	}
	out := *e
	if out.Data == nil {
		out.Data = map[string]any{}
	}
	re.Response.Header().Set("Cache-Control", "no-store")
	return re.JSON(out.Status, out)
}

// Error helpers for operations.

// Invalid is a 400 for one input field.
func Invalid(field, message string) *dropapi.Error {
	return &dropapi.Error{Status: http.StatusBadRequest, Code: dropapi.CodeInvalidInput, Message: message, Data: map[string]any{"field": field}}
}

// NotFound is a 404. Use it for records the caller may not see as well, so
// existence never leaks.
func NotFound(what string) *dropapi.Error {
	return &dropapi.Error{Status: http.StatusNotFound, Code: dropapi.CodeNotFound, Message: what + " not found."}
}

// Forbidden is a 403 for an action the caller's role does not allow.
func Forbidden(message string) *dropapi.Error {
	return &dropapi.Error{Status: http.StatusForbidden, Code: dropapi.CodeForbidden, Message: message}
}

// Conflict is a 409 with a stable code.
func Conflict(code, message string) *dropapi.Error {
	return &dropapi.Error{Status: http.StatusConflict, Code: code, Message: message}
}

// ServiceUnavailable is a 503 with a stable code.
func ServiceUnavailable(code, message string) *dropapi.Error {
	return &dropapi.Error{Status: http.StatusServiceUnavailable, Code: code, Message: message}
}

// Ownership helpers.

// LoadOwned returns the record of collection whose ownerField is the caller,
// or a 404 (the same answer for a missing record and another account's).
func (c *Ctx) LoadOwned(collection, id, ownerField, what string) (*core.Record, error) {
	return c.load(collection, id, ownerField, what, false)
}

// LoadVisible is LoadOwned that also lets an admin load any record.
func (c *Ctx) LoadVisible(collection, id, ownerField, what string) (*core.Record, error) {
	return c.load(collection, id, ownerField, what, true)
}

func (c *Ctx) load(collection, id, ownerField, what string, admins bool) (*core.Record, error) {
	if collection == "apps" {
		id = normalizeAppRecordID(id)
	}
	if !recordID.MatchString(id) {
		return nil, NotFound(what)
	}
	record, err := c.App.FindRecordById(collection, id)
	if err != nil {
		return nil, NotFound(what)
	}
	if record.GetString(ownerField) != c.Auth.Id && !(admins && c.Admin) {
		return nil, NotFound(what)
	}
	return record, nil
}
