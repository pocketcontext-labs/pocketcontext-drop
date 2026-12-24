package dropserver

import (
	"encoding/json"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/routine"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/subscriptions"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

const (
	realtimeTopicIncidents = "drop_incidents"
	realtimeTopicSupport   = "drop_support"
)

func matchRealtimeTopic(subKey, topic string) bool {
	return subKey == topic || strings.HasPrefix(subKey, topic+"?")
}

// bindRealtimeTopics guards custom /api/realtime subscriptions for raw SQLite
// tables (drop_incidents and drop_support_tickets/messages). Broadcast-time
// checks also re-verify live account state and tenant ownership (fail-closed).
func bindRealtimeTopics(app core.App) {
	app.OnRealtimeSubscribeRequest().BindFunc(func(e *core.RealtimeSubscribeRequestEvent) error {
		wantsIncidents := false
		wantsSupport := false
		for _, sub := range e.Subscriptions {
			if matchRealtimeTopic(sub, realtimeTopicIncidents) {
				wantsIncidents = true
			}
			if matchRealtimeTopic(sub, realtimeTopicSupport) {
				wantsSupport = true
			}
		}
		if wantsIncidents || wantsSupport {
			if e.Auth == nil || e.Auth.Collection().Name != "users" || e.Auth.GetBool("suspended") {
				return e.ForbiddenError("Realtime subscription requires an active user session.", nil)
			}
			role := e.Auth.GetString("role")
			if wantsIncidents && role != string(dropapi.RoleAdmin) && role != string(dropapi.RoleDeveloper) {
				return e.ForbiddenError("Incidents realtime subscription requires an admin or developer account.", nil)
			}
		}
		return e.Next()
	})
}

func broadcastRealtimeTopic(
	app core.App,
	topic string,
	payload map[string]any,
	allow func(user *core.Record) bool,
) {
	if app == nil {
		return
	}
	broker := app.SubscriptionsBroker()
	if broker == nil {
		return
	}

	type target struct {
		client subscriptions.Client
		authID string
		subs   []string
	}
	var targets []target
	for _, client := range broker.Clients() {
		if client == nil || client.IsDiscarded() {
			continue
		}
		rawSubs := client.Subscriptions(topic)
		if len(rawSubs) == 0 {
			continue
		}
		var matched []string
		for subKey := range rawSubs {
			if matchRealtimeTopic(subKey, topic) {
				matched = append(matched, subKey)
			}
		}
		if len(matched) == 0 {
			continue
		}
		auth, ok := client.Get(apis.RealtimeClientAuthKey).(*core.Record)
		if !ok || auth == nil || auth.Collection().Name != "users" {
			continue
		}
		targets = append(targets, target{
			client: client,
			authID: auth.Id,
			subs:   matched,
		})
	}
	if len(targets) == 0 {
		return
	}

	data, err := json.Marshal(payload)
	if err != nil {
		return
	}

	users := make(map[string]*core.Record, len(targets))
	for _, t := range targets {
		user, cached := users[t.authID]
		if !cached {
			rec, err := app.FindRecordById("users", t.authID)
			if err == nil && rec != nil && !rec.GetBool("suspended") {
				user = rec
			}
			users[t.authID] = user
		}
		if user == nil || !allow(user) {
			continue
		}
		client := t.client
		for _, subKey := range t.subs {
			msg := subscriptions.Message{
				Name: subKey,
				Data: data,
			}
			routine.FireAndForget(func() {
				client.Send(msg)
			})
		}
	}
}

// broadcastIncidentChange notifies subscribed browsers on /api/realtime when
// drop_incidents changes. Admins see all origins; developers see only custom
// app incidents they own; standard users never receive incident events.
func broadcastIncidentChange(app core.App, incidentID, origin, owner string) {
	broadcastRealtimeTopic(app, realtimeTopicIncidents, map[string]any{
		"action": "changed",
		"id":     incidentID,
	}, func(user *core.Record) bool {
		role := user.GetString("role")
		if role == string(dropapi.RoleAdmin) {
			return true
		}
		return role == string(dropapi.RoleDeveloper) &&
			origin == dropapi.IncidentOriginCustom &&
			owner != "" &&
			user.Id == owner
	})
}

// broadcastSupportChange notifies subscribed browsers on /api/realtime when
// drop_support_tickets or drop_support_messages changes. Internal notes are
// delivered strictly to admins.
func broadcastSupportChange(app core.App, ticketID, owner string, internalNote bool) {
	broadcastRealtimeTopic(app, realtimeTopicSupport, map[string]any{
		"action": "changed",
		"id":     ticketID,
	}, func(user *core.Record) bool {
		if user.GetString("role") == string(dropapi.RoleAdmin) {
			return true
		}
		return !internalNote && owner != "" && user.Id == owner
	})
}
