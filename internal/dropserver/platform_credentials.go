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
	"net/mail"
	"strconv"
	"strings"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/hook"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/awsx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dnsx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droppolicy"
)

// Platform credentials (docs/hosting.md#platform-credentials): the control
// plane's own SMTP account and Cloudflare DNS token, stored in the private
// table drop_platform_credentials so a new machine needs only its instance
// role, the restored database and a minimal configuration. The owner chose
// to keep them in the database, which Litestream replicates to S3, so they
// are envelope-encrypted with AWS KMS: a fresh data key per value
// (GenerateDataKey), AES-256-GCM in process, and only the ciphertext, the
// wrapped key, the key ARN and the encryption context are stored. The
// encryption context binds a value to its name and to this instance's
// domain; the GCM authenticated data adds the version. Values are decrypted
// at start (and when set), held only in memory and never returned, logged
// or written to an event. A stored value takes precedence over the
// environment configuration (DROP_SMTP_*, DROP_DNS_*), which stays the
// fallback, so an instance without stored values behaves as before.
//
// App secrets are unaffected: their values live only in SSM and the server
// holds a write-only store (ops_secrets.go).

const platformStoreKey = "dropPlatformCredentials"

// platformKMSTimeout bounds one KMS call (a set's transaction waits on it).
const platformKMSTimeout = 15 * time.Second

// platformRetryInterval is how often values that could not be decrypted are
// tried again.
const platformRetryInterval = time.Minute

// platformState is the decrypted credentials in memory, per app.
type platformState struct {
	mu   sync.Mutex
	smtp *dropapi.SMTPCredential
	dns  *dropapi.DNSCredential
	// dnsZone is the provider built from dns.
	dnsZone dnsx.Provider
	// loaded maps a name to the version in memory; pending names a stored
	// value that could not be decrypted yet.
	loaded  map[string]int
	pending map[string]bool
	// The SMTP settings core applied from the environment, restored when no
	// stored smtp credential is in use.
	baselineSet  bool
	baseSMTP     core.SMTPConfig
	baseFrom     string
	baseSendName string
}

func platformOf(app core.App) *platformState {
	return app.Store().GetOrSet(platformStoreKey, func() any {
		return &platformState{}
	}).(*platformState)
}

// platformContext is the KMS encryption context of a credential: its name
// and the hosted domain (a value from another instance or name never opens).
func platformContext(app core.App, name string) map[string]string {
	domain := accountsOf(app).domain
	if domain == "" {
		domain = "local"
	}
	return map[string]string{"drop:purpose": "platform-credential", "drop:credential": name, "drop:domain": domain}
}

// platformAAD is the GCM authenticated data: the context plus the version, so
// a row's ciphertext cannot be swapped into another row or version.
func platformAAD(encryptionContext map[string]string, version int) []byte {
	return []byte("drop.platform_credential/v1\x00" + encryptionContext["drop:credential"] + "\x00" + encryptionContext["drop:domain"] + "\x00" + strconv.Itoa(version))
}

func init() {
	register("platform_credential.list", platformCredentialList)
	register("platform_credential.set", platformCredentialSet)
	registerPre("platform_credential.set", platformCredentialSetPre)
	register("platform_credential.delete", platformCredentialDelete)
}

// plainLine accepts a non-empty value without control characters.
func plainLine(value string, max int) bool {
	if value == "" || len(value) > max {
		return false
	}
	for _, r := range value {
		if r < ' ' || r == 0x7f {
			return false
		}
	}
	return true
}

func plainAddress(address string) bool {
	parsed, err := mail.ParseAddress(address)
	return err == nil && parsed.Address == address && parsed.Name == "" && !strings.ContainsAny(address, "\r\n")
}

// checkSMTP validates an smtp credential. Messages never echo a value.
func checkSMTP(in *dropapi.SMTPCredential) error {
	if in.TLS == "" {
		in.TLS = "tls"
	}
	switch {
	case !plainLine(in.Host, 253) || strings.ContainsAny(in.Host, " /"):
		return Invalid("smtp.host", "host is the SMTP server's host name.")
	case in.Port < 1 || in.Port > 65535:
		return Invalid("smtp.port", "port is 1-65535.")
	case !plainLine(in.Username, 1024):
		return Invalid("smtp.username", "username is 1-1024 characters without control characters.")
	case !plainLine(in.Password, 4096):
		return Invalid("smtp.password", "password is 1-4096 characters without control characters.")
	case !plainAddress(in.From):
		return Invalid("smtp.from", "from is a plain email address.")
	case in.TLS != "tls" && in.TLS != "starttls":
		return Invalid("smtp.tls", "tls is tls or starttls.")
	}
	if smtpConfig(in).Validate() != nil {
		return Invalid("smtp", "The SMTP settings are not valid.")
	}
	return nil
}

func checkDNS(in *dropapi.DNSCredential) error {
	if !dropapi.DNSZoneIDPattern.MatchString(in.ZoneID) {
		return Invalid("dns.zone_id", "zone_id is the Cloudflare zone ID, 32 lower-case hex characters.")
	}
	if !dnsx.ValidToken(in.Token) {
		return Invalid("dns.token", "token is one Cloudflare API token, 1-1024 printable characters without spaces.")
	}
	return nil
}

func smtpConfig(in *dropapi.SMTPCredential) core.SMTPConfig {
	return core.SMTPConfig{Enabled: true, Host: in.Host, Port: in.Port, Username: in.Username, Password: in.Password, TLS: in.TLS == "tls", AuthMethod: "PLAIN"}
}

// decodeCredential parses and checks a decrypted value.
func decodeCredential(name string, plain []byte) (any, error) {
	switch name {
	case dropapi.PlatformCredentialSMTP:
		var v dropapi.SMTPCredential
		if err := json.Unmarshal(plain, &v); err != nil || checkSMTP(&v) != nil {
			return nil, errors.New("the stored smtp credential is malformed")
		}
		return &v, nil
	case dropapi.PlatformCredentialDNS:
		var v dropapi.DNSCredential
		if err := json.Unmarshal(plain, &v); err != nil || checkDNS(&v) != nil {
			return nil, errors.New("the stored dns credential is malformed")
		}
		return &v, nil
	}
	return nil, fmt.Errorf("unknown platform credential %q", name)
}

type platformRow struct {
	Name              string `db:"name"`
	Ciphertext        []byte `db:"ciphertext"`
	WrappedKey        []byte `db:"wrapped_key"`
	KeyARN            string `db:"key_arn"`
	EncryptionContext string `db:"encryption_context"`
	Version           int    `db:"version"`
	Length            int    `db:"length"`
	SetBy             string `db:"set_by"`
	Updated           string `db:"updated"`
}

func platformRows(app core.App) ([]platformRow, error) {
	var rows []platformRow
	err := app.DB().NewQuery("SELECT name, ciphertext, wrapped_key, key_arn, encryption_context, version, length, set_by, updated FROM drop_platform_credentials ORDER BY name").All(&rows)
	return rows, err
}

func platformRowOf(app core.App, name string) (*platformRow, error) {
	var row platformRow
	err := app.DB().NewQuery("SELECT name, ciphertext, wrapped_key, key_arn, encryption_context, version, length, set_by, updated FROM drop_platform_credentials WHERE name={:name}").Bind(dbx.Params{"name": name}).One(&row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// openRow decrypts one stored value. The stored context must equal this
// instance's: a value sealed for another domain or name never opens.
func openRow(ctx context.Context, app core.App, keys awsx.KeyService, row platformRow) (any, error) {
	want := platformContext(app, row.Name)
	var stored map[string]string
	if err := json.Unmarshal([]byte(row.EncryptionContext), &stored); err != nil || len(stored) != len(want) {
		return nil, errors.New("the stored encryption context does not match this instance")
	}
	for k, v := range want {
		if stored[k] != v {
			return nil, errors.New("the stored encryption context does not match this instance")
		}
	}
	ctx, cancel := context.WithTimeout(ctx, platformKMSTimeout)
	defer cancel()
	plain, err := awsx.Open(ctx, keys, awsx.Sealed{Ciphertext: row.Ciphertext, WrappedKey: row.WrappedKey, KeyARN: row.KeyARN}, want, platformAAD(want, row.Version))
	if err != nil {
		return nil, err
	}
	defer clear(plain)
	return decodeCredential(row.Name, plain)
}

// install puts a decrypted value in memory and applies it.
func (st *platformState) install(app core.App, name string, version int, value any) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.loaded == nil {
		st.loaded, st.pending = map[string]int{}, map[string]bool{}
	}
	switch v := value.(type) {
	case *dropapi.SMTPCredential:
		st.smtp = v
	case *dropapi.DNSCredential:
		build := servicesOf(app).NewDNS
		if build == nil {
			build = func(zoneID, token string) (dnsx.Provider, error) { return dnsx.NewCloudflareToken(zoneID, token) }
		}
		zone, err := build(v.ZoneID, v.Token)
		if err != nil {
			return errors.New("the dns credential cannot build a zone client")
		}
		st.dns, st.dnsZone = v, zone
	default:
		return fmt.Errorf("unknown platform credential %q", name)
	}
	st.loaded[name] = version
	delete(st.pending, name)
	st.applySMTPLocked(app)
	return nil
}

// forget drops a name from memory (deleted), falling back to the environment.
func (st *platformState) forget(app core.App, name string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	switch name {
	case dropapi.PlatformCredentialSMTP:
		st.smtp = nil
	case dropapi.PlatformCredentialDNS:
		st.dns, st.dnsZone = nil, nil
	}
	delete(st.loaded, name)
	delete(st.pending, name)
	st.applySMTPLocked(app)
}

func (st *platformState) markPending(name string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.pending == nil {
		st.loaded, st.pending = map[string]int{}, map[string]bool{}
	}
	st.pending[name] = true
}

func (st *platformState) captureBaselineLocked(app core.App) {
	if st.baselineSet {
		return
	}
	settings := app.Settings()
	st.baseSMTP, st.baseFrom, st.baseSendName = settings.SMTP, settings.Meta.SenderAddress, settings.Meta.SenderName
	st.baselineSet = true
}

// applySMTPLocked makes the mailer use the stored smtp credential, or the
// environment's settings without one. Only memory changes: settings are
// never saved, which would write the password into the database.
func (st *platformState) applySMTPLocked(app core.App) {
	st.captureBaselineLocked(app)
	settings := app.Settings()
	if st.smtp != nil {
		settings.SMTP = smtpConfig(st.smtp)
		settings.Meta.SenderAddress = st.smtp.From
		return
	}
	settings.SMTP, settings.Meta.SenderAddress = st.baseSMTP, st.baseFrom
}

// currentDNS is the zone the DNS sync uses: the stored credential's (only
// with a valid app domain), else the environment's.
func currentDNS(app core.App) dnsx.Provider {
	st := platformOf(app)
	st.mu.Lock()
	zone := st.dnsZone
	st.mu.Unlock()
	if zone != nil {
		if !ValidAppDomain(servicesOf(app).AppDomain) {
			return nil
		}
		return zone
	}
	return servicesOf(app).DNS
}

// LoadPlatformCredentials decrypts every stored credential that is not in
// memory yet (at start, then every minute for those that failed). A failure
// is logged with the name and the AWS error code only; the environment
// configuration stays in use for that name meanwhile.
func LoadPlatformCredentials(ctx context.Context, app core.App) {
	st := platformOf(app)
	st.mu.Lock()
	st.captureBaselineLocked(app)
	st.mu.Unlock()
	rows, err := platformRows(app)
	if err != nil {
		app.Logger().Error("Drop could not read the platform credentials", "error", err.Error())
		return
	}
	keys := servicesOf(app).Keys
	for _, row := range rows {
		if !dropapi.KnownPlatformCredential(row.Name) {
			continue
		}
		st.mu.Lock()
		have, ok := st.loaded[row.Name]
		st.mu.Unlock()
		if ok && have == row.Version {
			continue
		}
		if keys == nil {
			st.markPending(row.Name)
			app.Logger().Warn("Drop cannot decrypt a stored platform credential without KMS", "name", row.Name)
			continue
		}
		value, err := openRow(ctx, app, keys, row)
		if err == nil {
			err = st.install(app, row.Name, row.Version, value)
		}
		if err != nil {
			st.markPending(row.Name)
			app.Logger().Error("Drop could not decrypt a platform credential", "name", row.Name, "version", row.Version, "code", awsx.ErrorCode(err))
			continue
		}
		app.Logger().Info("Drop uses a stored platform credential", "name", row.Name, "version", row.Version)
	}
	if name := dropapi.PlatformCredentialDNS; st.has(name) {
		nudgeDNS(app)
	}
}

func (st *platformState) has(name string) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	_, ok := st.loaded[name]
	return ok
}

func (st *platformState) anyPending() bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	return len(st.pending) > 0
}

// startPlatformCredentials runs at start (Hooks.OnServeStart), after core
// applied the hosted configuration.
func startPlatformCredentials(app core.App) {
	LoadPlatformCredentials(context.Background(), app)
	if accountsOf(app).hosted && !app.Settings().SMTP.Enabled {
		app.Logger().Warn("Drop has no SMTP configuration: sign-in email is off until DROP_SMTP_* or the smtp platform credential is set")
	}
}

func runPlatformCredentialRetry(ctx context.Context, app core.App) {
	ticker := time.NewTicker(platformRetryInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if platformOf(app).anyPending() {
				LoadPlatformCredentials(ctx, app)
			}
		}
	}
}

// bindPlatformMail keeps a hosted server from ever falling back to
// PocketBase's sendmail (a local tool) when no SMTP account is configured,
// and re-applies the credentials after a settings reload.
func bindPlatformMail(app core.App) {
	app.OnMailerSend().Bind(&hook.Handler[*core.MailerEvent]{Id: "dropEmailLogo", Priority: -50, Func: func(e *core.MailerEvent) error {
		if e.Message != nil && strings.Contains(e.Message.HTML, "cid:"+droppolicy.EmailLogoCID) {
			if e.Message.InlineAttachments == nil {
				e.Message.InlineAttachments = map[string]io.Reader{}
			}
			e.Message.InlineAttachments[droppolicy.EmailLogoCID] = bytes.NewReader(droppolicy.EmailLogoPNG)
		}
		return e.Next()
	}})
	if accountsOf(app).hosted {
		app.OnMailerSend().Bind(&hook.Handler[*core.MailerEvent]{Id: "dropNoSendmail", Priority: -100, Func: func(e *core.MailerEvent) error {
			if !e.App.Settings().SMTP.Enabled {
				return errors.New("drop has no SMTP configuration")
			}
			return e.Next()
		}})
	}
	app.OnSettingsReload().BindFunc(func(e *core.SettingsReloadEvent) error {
		err := e.Next()
		st := platformOf(e.App)
		st.mu.Lock()
		if st.baselineSet {
			st.applySMTPLocked(e.App)
		}
		st.mu.Unlock()
		return err
	})
}

// credentialOut is a credential's metadata and what the server uses now.
func credentialOut(app core.App, name string, row *platformRow) dropapi.PlatformCredential {
	out := dropapi.PlatformCredential{Name: name, InUse: dropapi.CredentialSourceNone}
	if row != nil {
		out.Stored, out.Version, out.Length, out.KeyARN, out.SetBy, out.Updated = true, row.Version, row.Length, row.KeyARN, row.SetBy, row.Updated
	}
	st := platformOf(app)
	st.mu.Lock()
	_, loaded := st.loaded[name]
	out.Pending = st.pending[name]
	baseSMTP := st.baseSMTP.Enabled || (!st.baselineSet && app.Settings().SMTP.Enabled)
	st.mu.Unlock()
	switch name {
	case dropapi.PlatformCredentialSMTP:
		if loaded {
			out.InUse = dropapi.CredentialSourceDatabase
		} else if baseSMTP {
			out.InUse = dropapi.CredentialSourceEnvironment
		}
	case dropapi.PlatformCredentialDNS:
		if !ValidAppDomain(servicesOf(app).AppDomain) {
			break
		}
		if loaded {
			out.InUse = dropapi.CredentialSourceDatabase
		} else if servicesOf(app).DNS != nil {
			out.InUse = dropapi.CredentialSourceEnvironment
		}
	}
	return out
}

func platformCredentialList(c *Ctx, _ *dropapi.MeInput) (any, error) {
	rows, err := platformRows(c.App)
	if err != nil {
		return nil, err
	}
	byName := map[string]*platformRow{}
	for i := range rows {
		byName[rows[i].Name] = &rows[i]
	}
	s := servicesOf(c.App)
	out := dropapi.PlatformCredentialList{Credentials: []dropapi.PlatformCredential{}, KeyConfigured: s.Keys != nil && s.KMSKeyID != ""}
	for _, name := range dropapi.PlatformCredentialNames {
		out.Credentials = append(out.Credentials, credentialOut(c.App, name, byName[name]))
	}
	return out, nil
}

func checkPlatformName(name string) error {
	if !dropapi.KnownPlatformCredential(name) {
		return Invalid("name", "name is one of "+strings.Join(dropapi.PlatformCredentialNames, ", ")+".")
	}
	return nil
}

func credentialsUnavailable() *dropapi.Error {
	return &dropapi.Error{Status: http.StatusServiceUnavailable, Code: dropapi.CodeCredentialsUnavailable,
		Message: "This server cannot store platform credentials: it needs KMS and DROP_KMS_KEY_ID (or --fake-aws)."}
}

type preparedPlatformSeal struct {
	name        string
	value       any
	fields      []string
	version     int
	plainLen    int
	sealed      awsx.Sealed
	contextJSON string
}

// platformCredentialSetPre calls KMS GenerateDataKey outside SQLite's write lock.
func platformCredentialSetPre(c *Ctx, in *dropapi.PlatformCredentialSetInput) (any, error) {
	if err := checkPlatformName(in.Name); err != nil {
		return nil, err
	}
	var value any
	var fields []string
	switch in.Name {
	case dropapi.PlatformCredentialSMTP:
		if in.SMTP == nil || in.DNS != nil {
			return nil, Invalid("smtp", "Give exactly the smtp object for name smtp.")
		}
		if err := checkSMTP(in.SMTP); err != nil {
			return nil, err
		}
		value, fields = in.SMTP, []string{"host", "port", "username", "password", "from", "tls"}
	case dropapi.PlatformCredentialDNS:
		if in.DNS == nil || in.SMTP != nil {
			return nil, Invalid("dns", "Give exactly the dns object for name dns.")
		}
		if err := checkDNS(in.DNS); err != nil {
			return nil, err
		}
		value, fields = in.DNS, []string{"zone_id", "token"}
	}
	s := servicesOf(c.App)
	if s.Keys == nil || s.KMSKeyID == "" {
		return nil, credentialsUnavailable()
	}
	plain, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	defer clear(plain)
	existing, err := platformRowOf(c.App, in.Name)
	if err != nil {
		return nil, err
	}
	version := 1
	if existing != nil {
		version = existing.Version + 1
	}
	encryptionContext := platformContext(c.App, in.Name)
	ctx, cancel := c.storeContext()
	sealed, err := awsx.Seal(ctx, s.Keys, s.KMSKeyID, encryptionContext, platformAAD(encryptionContext, version), plain)
	cancel()
	if err != nil {
		// A KMS error never carries the value, but log only its code.
		c.App.Logger().Error("Drop platform credential store failed", "name", in.Name, "code", awsx.ErrorCode(err))
		return nil, &dropapi.Error{Status: http.StatusBadGateway, Code: dropapi.CodeCredentialStoreFailed,
			Message: "KMS did not encrypt the credential. Nothing changed; please retry."}
	}
	contextJSON, err := json.Marshal(encryptionContext)
	if err != nil {
		return nil, err
	}
	return &preparedPlatformSeal{
		name:        in.Name,
		value:       value,
		fields:      fields,
		version:     version,
		plainLen:    len(plain),
		sealed:      sealed,
		contextJSON: string(contextJSON),
	}, nil
}

func platformCredentialSet(c *Ctx, in *dropapi.PlatformCredentialSetInput) (any, error) {
	prep, _ := c.pre.(*preparedPlatformSeal)
	if prep == nil || prep.name != in.Name {
		return nil, credentialsUnavailable()
	}
	existing, err := platformRowOf(c.App, in.Name)
	if err != nil {
		return nil, err
	}
	expectedVersion := 1
	if existing != nil {
		expectedVersion = existing.Version + 1
	}
	if prep.version != expectedVersion {
		return nil, Conflict("credential_conflict", "Another platform credential update happened concurrently; retry.")
	}
	now := time.Now().UTC().Format("2006-01-02 15:04:05.000Z")
	if err := waitExec(c.App, `INSERT INTO drop_platform_credentials (name, ciphertext, wrapped_key, key_arn, encryption_context, version, length, set_by, updated)
		VALUES ({:name}, {:ciphertext}, {:wrapped}, {:arn}, {:context}, {:version}, {:length}, {:by}, {:updated})
		ON CONFLICT(name) DO UPDATE SET ciphertext=excluded.ciphertext, wrapped_key=excluded.wrapped_key, key_arn=excluded.key_arn,
		encryption_context=excluded.encryption_context, version=excluded.version, length=excluded.length, set_by=excluded.set_by, updated=excluded.updated`,
		dbx.Params{"name": in.Name, "ciphertext": prep.sealed.Ciphertext, "wrapped": prep.sealed.WrappedKey, "arn": prep.sealed.KeyARN, "context": prep.contextJSON,
			"version": prep.version, "length": prep.plainLen, "by": c.Auth.Id, "updated": now}); err != nil {
		return nil, err
	}
	c.Event(Event{Detail: map[string]any{"name": in.Name, "version": prep.version, "length": prep.plainLen, "key_arn": prep.sealed.KeyARN, "fields": prep.fields}})
	name := in.Name
	version := prep.version
	value := prep.value
	row := &platformRow{Name: in.Name, Version: version, Length: prep.plainLen, KeyARN: prep.sealed.KeyARN, SetBy: c.Auth.Id, Updated: now}
	c.AnswerAfterReplica() // a lost write would bring the previous credential back
	c.afterCommit = func(target core.App) {
		if err := platformOf(target).install(target, name, version, value); err != nil {
			platformOf(target).markPending(name)
			target.Logger().Error("Drop could not apply a platform credential", "name", name)
		}
		if name == dropapi.PlatformCredentialDNS {
			nudgeDNS(target)
		}
	}
	out := credentialOut(c.App, name, row)
	out.InUse = dropapi.CredentialSourceDatabase
	if name == dropapi.PlatformCredentialDNS && !ValidAppDomain(servicesOf(c.App).AppDomain) {
		out.InUse = dropapi.CredentialSourceNone
	}
	out.Pending = false
	return dropapi.PlatformCredentialResult{Credential: out}, nil
}

func platformCredentialDelete(c *Ctx, in *dropapi.PlatformCredentialNameInput) (any, error) {
	if err := checkPlatformName(in.Name); err != nil {
		return nil, err
	}
	existing, err := platformRowOf(c.App, in.Name)
	if err != nil {
		return nil, err
	}
	if existing == nil {
		return nil, NotFound("Platform credential")
	}
	if err := waitExec(c.App, "DELETE FROM drop_platform_credentials WHERE name={:name}", dbx.Params{"name": in.Name}); err != nil {
		return nil, err
	}
	c.Event(Event{Detail: map[string]any{"name": in.Name, "version": existing.Version}})
	name := in.Name
	c.AnswerAfterReplica() // a lost removal would bring the credential back
	c.afterCommit = func(target core.App) {
		platformOf(target).forget(target, name)
		if name == dropapi.PlatformCredentialDNS {
			nudgeDNS(target)
		}
	}
	// What the server falls back to once the deletion commits.
	out := credentialOut(c.App, name, nil)
	if out.InUse == dropapi.CredentialSourceDatabase {
		out.InUse = dropapi.CredentialSourceNone
		if name == dropapi.PlatformCredentialSMTP && platformOf(c.App).baseSMTP.Enabled {
			out.InUse = dropapi.CredentialSourceEnvironment
		}
		if name == dropapi.PlatformCredentialDNS && servicesOf(c.App).DNS != nil {
			out.InUse = dropapi.CredentialSourceEnvironment
		}
	}
	return dropapi.PlatformCredentialDeleteResult{Deleted: name, InUse: out.InUse}, nil
}
