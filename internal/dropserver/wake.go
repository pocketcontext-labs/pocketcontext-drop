package dropserver

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/hook"

	"github.com/pocketcontext-labs/pocketcontext-core/wakestream"
	"github.com/pocketcontext-labs/pocketcontext-core/wakewebhook"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

var dropWakeTopics = []string{dropapi.WakeTopicSupport, dropapi.WakeTopicIncidents}

const (
	wakeKeyFileName     = "drop-wake.key"
	wakeWebhookFileName = "drop-wake-webhook.json"
	wakePathsStoreKey   = "dropWakePaths"
)

type wakePaths struct {
	keyPath     string
	webhookPath string
}

func init() {
	register("wake.status", wakeStatus)
	register("wake.token", wakeToken)
	register("wake.test", wakeTest)
	register("wake_webhook.status", wakeWebhookStatus)
	register("wake_webhook.set", wakeWebhookSet)
	register("wake_webhook.test", wakeWebhookTest)
}

func bindWake(app core.App, livePath, domain string) {
	cacheDir := filepath.Dir(livePath)
	if cacheDir == "" || cacheDir == "." {
		cacheDir = app.DataDir()
	}
	paths := wakePaths{
		keyPath:     filepath.Join(cacheDir, wakeKeyFileName),
		webhookPath: filepath.Join(cacheDir, wakeWebhookFileName),
	}
	app.Store().Set(wakePathsStoreKey, paths)

	broker := wakestream.New(wakestream.Config{
		KeyPath:            paths.keyPath,
		DisableDropForward: true,
		WakeHost:           strings.TrimSpace(domain),
	})
	broker.Attach(app)

	dispatcher := wakewebhook.New(wakewebhook.Config{
		StorePath: paths.webhookPath,
		AppName:   "drop",
		Origin: func() string {
			if raw := strings.TrimSpace(app.Settings().Meta.AppURL); raw != "" {
				return strings.TrimRight(raw, "/")
			}
			if d := strings.TrimSpace(domain); d != "" {
				return "https://" + d
			}
			return ""
		},
	})
	dispatcher.Attach(app)
}

// registerWakeRoute exposes ONLY GET /.well-known/drop/wake (authenticated by
// pcw1. HMAC bearer tokens minted by admins via wake.token). Management stays
// strictly on admin POST /api/drop/op operations so non-admin Drop users never
// reach wake token or webhook controls.
//
// It binds ahead of PocketBase's auth-token middleware because pcw1.* bearer
// tokens are HMAC-signed doorbell tokens rather than PocketBase user JWTs.
func registerWakeRoute(e *core.ServeEvent) {
	e.Router.Bind(&hook.Handler[*core.RequestEvent]{
		Id:       "dropWakeStreamSSE",
		Priority: apis.DefaultLoadAuthTokenMiddlewarePriority - 1,
		Func: func(re *core.RequestEvent) error {
			if re.Request.Method != http.MethodGet || re.Request.URL.Path != dropapi.WakeRoute {
				return re.Next()
			}
			broker := wakestream.FromApp(re.App)
			if broker == nil {
				return re.JSON(http.StatusServiceUnavailable, map[string]any{"message": "wake stream unavailable"})
			}
			return broker.ServeSSE(re.Response, re.Request)
		},
	})
}

func resetWakeOnRestore(app core.App) {
	if raw, ok := app.Store().Get(wakePathsStoreKey).(wakePaths); ok {
		_ = os.Remove(raw.keyPath)
		_ = os.Remove(raw.webhookPath)
	}
	if broker := wakestream.FromApp(app); broker != nil {
		_, _, _ = broker.MintToken(true, nil)
	}
	if dispatcher := wakewebhook.FromApp(app); dispatcher != nil {
		_, _ = dispatcher.Update(wakewebhook.UpdateInput{Clear: true})
	}
}

func notifyWakeSupport(app core.App, event, ticketID, summary string) {
	wakestream.Ring(app, dropapi.WakeTopicSupport)
	wakewebhook.Notify(app, wakewebhook.Event{
		Event:    event,
		TopicID:  dropapi.WakeTopicSupport,
		RecordID: ticketID,
		Summary:  summary,
	})
}

func notifyWakeIncident(app core.App, event, incidentID, summary string) {
	wakestream.Ring(app, dropapi.WakeTopicIncidents)
	wakewebhook.Notify(app, wakewebhook.Event{
		Event:    event,
		TopicID:  dropapi.WakeTopicIncidents,
		RecordID: incidentID,
		Summary:  summary,
	})
}

func wakeStatus(c *Ctx, _ *dropapi.MeInput) (any, error) {
	broker := wakestream.FromApp(c.App)
	if broker == nil {
		return dropapi.WakeStatusResult{
			Mode:            "disabled",
			WakePath:        dropapi.WakeRoute,
			ConnectedTopics: []string{},
			AvailableTopics: append([]string(nil), dropWakeTopics...),
		}, nil
	}
	st := broker.Status()
	connected := st.ConnectedTopics
	if connected == nil {
		connected = []string{}
	}
	return dropapi.WakeStatusResult{
		Mode:                st.Mode,
		Configured:          st.Configured,
		WakePath:            st.WakePath,
		WakeHost:            st.WakeHost,
		SubscribersTotal:    st.SubscribersTotal,
		WildcardSubscribers: st.WildcardSubscribers,
		ConnectedTopics:     connected,
		AvailableTopics:     append([]string(nil), dropWakeTopics...),
	}, nil
}

func wakeToken(c *Ctx, in *dropapi.WakeTokenInput) (any, error) {
	broker := wakestream.FromApp(c.App)
	if broker == nil {
		return nil, ServiceUnavailable("wake_unavailable", "Wake stream is not configured on this server.")
	}
	token, cleanTopics, err := broker.MintToken(in.Rotate, in.Topics)
	if err != nil {
		return nil, Invalid("topics", err.Error())
	}
	topicForStats := ""
	if len(cleanTopics) == 1 {
		topicForStats = cleanTopics[0]
	}
	qid, seq, subs := broker.Stats(topicForStats)
	st := broker.Status()
	if cleanTopics == nil {
		cleanTopics = []string{}
	}
	c.Event(Event{Detail: map[string]any{
		"rotate": in.Rotate,
		"topics": cleanTopics,
	}})
	return dropapi.WakeTokenResult{
		Token:       token,
		WakePath:    st.WakePath,
		WakeHost:    st.WakeHost,
		Mode:        st.Mode,
		Rotatable:   true,
		Topics:      cleanTopics,
		QueueID:     qid,
		Seq:         seq,
		Subscribers: subs,
	}, nil
}

func wakeTest(c *Ctx, in *dropapi.WakeTestInput) (any, error) {
	broker := wakestream.FromApp(c.App)
	if broker == nil {
		return nil, ServiceUnavailable("wake_unavailable", "Wake stream is not configured on this server.")
	}
	topic := wakestream.SanitizeTopic(in.Topic)
	seq := broker.Ring(topic)
	_, _, subs := broker.Stats(topic)
	c.Event(Event{Detail: map[string]any{"topic": topic, "seq": seq}})
	return dropapi.WakeTestResult{
		OK:          true,
		Topic:       topic,
		Seq:         seq,
		Subscribers: subs,
	}, nil
}

func wakeWebhookStatus(c *Ctx, _ *dropapi.MeInput) (any, error) {
	dispatcher := wakewebhook.FromApp(c.App)
	if dispatcher == nil {
		return dropapi.WakeWebhookStatusResult{
			Topics:          []string{},
			AvailableTopics: append([]string(nil), dropWakeTopics...),
		}, nil
	}
	st := dispatcher.Status()
	topics := st.Topics
	if topics == nil {
		topics = []string{}
	}
	return dropapi.WakeWebhookStatusResult{
		Enabled:          st.Enabled,
		URLConfigured:    st.URLConfigured,
		ReceiverHost:     st.ReceiverHost,
		SecretConfigured: st.SecretConfigured,
		Topics:           topics,
		AvailableTopics:  append([]string(nil), dropWakeTopics...),
		LastStatus:       st.LastStatus,
		LastError:        st.LastError,
		LastDeliveryAt:   st.LastDeliveryAt,
		LastTestOK:       st.LastTestOK,
		LastTestAt:       st.LastTestAt,
	}, nil
}

func wakeWebhookSet(c *Ctx, in *dropapi.WakeWebhookSetInput) (any, error) {
	dispatcher := wakewebhook.FromApp(c.App)
	if dispatcher == nil {
		return nil, ServiceUnavailable("wake_unavailable", "Wake webhook is not configured on this server.")
	}
	secret := in.Secret
	if in.ClearSecret {
		empty := ""
		secret = &empty
	}
	update := wakewebhook.UpdateInput{
		Enabled: in.Enabled,
		URL:     in.URL,
		Secret:  secret,
		Topics:  in.Topics,
		Clear:   in.Clear,
	}
	st, err := dispatcher.Update(update)
	if err != nil {
		return nil, Invalid("url", err.Error())
	}
	topics := st.Topics
	if topics == nil {
		topics = []string{}
	}
	c.Event(Event{Detail: map[string]any{
		"enabled":           st.Enabled,
		"url_configured":    st.URLConfigured,
		"receiver_host":     st.ReceiverHost,
		"secret_configured": st.SecretConfigured,
		"topics":            topics,
	}})
	return dropapi.WakeWebhookStatusResult{
		Enabled:          st.Enabled,
		URLConfigured:    st.URLConfigured,
		ReceiverHost:     st.ReceiverHost,
		SecretConfigured: st.SecretConfigured,
		Topics:           topics,
		AvailableTopics:  append([]string(nil), dropWakeTopics...),
		LastStatus:       st.LastStatus,
		LastError:        st.LastError,
		LastDeliveryAt:   st.LastDeliveryAt,
		LastTestOK:       st.LastTestOK,
		LastTestAt:       st.LastTestAt,
	}, nil
}

func wakeWebhookTest(c *Ctx, in *dropapi.WakeWebhookTestInput) (any, error) {
	dispatcher := wakewebhook.FromApp(c.App)
	if dispatcher == nil {
		return nil, ServiceUnavailable("wake_unavailable", "Wake webhook is not configured on this server.")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	res, err := dispatcher.Test(ctx, wakestream.SanitizeTopic(in.Topic))
	if err != nil {
		return nil, Invalid("url", err.Error())
	}
	_ = WriteEvent(c.App, EventRecord{
		Action: "wake_webhook.test",
		Actor:  c.Auth.Id,
		Detail: map[string]any{"ok": res.OK, "status_code": res.StatusCode},
	})
	return dropapi.WakeWebhookTestResult{
		OK:         res.OK,
		StatusCode: res.StatusCode,
		Error:      res.Error,
	}, nil
}
