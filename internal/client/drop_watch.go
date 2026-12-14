package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/pocketcontext-labs/pocketcontext-core/wakewatch"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/appconfig"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

var watchValueFlags = []string{
	"url", "wake-token", "topic", "runner", "mcp-server", "cmd", "cwd",
	"codex-thread", "tmux-target", "agy-project", "agy-conversation", "agy-mode",
}

var watchBoolFlags = []string{"allow-all", "dry-run", "once"}

func buildDropWatchOptions(a *args, base, token string, streamHTTP *http.Client) (wakewatch.Options, error) {
	if err := a.need(0, "watch [--url URL | --db PATH] [--wake-token TOKEN] [--topic support,incidents] [--runner claude|codex|agy|tmux|exec] [--mcp-server NAME] [--cmd CMD] [--cwd DIR] [--codex-thread ID] [--tmux-target PANE] [--allow-all] [--dry-run] [--once]"); err != nil {
		return wakewatch.Options{}, err
	}
	if token == "" {
		token = strings.TrimSpace(a.flags["wake-token"])
	}
	if token == "" {
		token = strings.TrimSpace(os.Getenv(appconfig.Identity.EnvPrefix + "_WAKE_TOKEN"))
	}
	if token == "" {
		token = strings.TrimSpace(os.Getenv("POCKETCONTEXT_WAKE_TOKEN"))
	}

	var topics []string
	if raw := strings.TrimSpace(a.flags["topic"]); raw != "" {
		for _, part := range strings.Split(raw, ",") {
			if t := strings.TrimSpace(part); t != "" {
				topics = append(topics, t)
			}
		}
	}

	runner := strings.TrimSpace(a.flags["runner"])
	if runner == "" {
		if strings.TrimSpace(a.flags["cmd"]) != "" {
			runner = "exec"
		} else if strings.TrimSpace(a.flags["tmux-target"]) != "" {
			runner = "tmux"
		} else {
			runner = "claude"
		}
	}
	mcpServer := strings.TrimSpace(a.flags["mcp-server"])
	if mcpServer == "" {
		mcpServer = "drop"
	}

	target := wakewatch.Target{
		Runner:          runner,
		Cmd:             strings.TrimSpace(a.flags["cmd"]),
		Cwd:             strings.TrimSpace(a.flags["cwd"]),
		MCPServer:       mcpServer,
		AllowAll:        a.bools["allow-all"],
		CodexThread:     strings.TrimSpace(a.flags["codex-thread"]),
		TmuxTarget:      strings.TrimSpace(a.flags["tmux-target"]),
		AgyProject:      strings.TrimSpace(a.flags["agy-project"]),
		AgyConversation: strings.TrimSpace(a.flags["agy-conversation"]),
		AgyMode:         strings.TrimSpace(a.flags["agy-mode"]),
	}
	if err := wakewatch.ValidateTarget(target); err != nil {
		return wakewatch.Options{}, fail(2, "%v", err)
	}

	return wakewatch.Options{
		BaseURL:    base,
		WakeToken:  token,
		Topics:     topics,
		HTTPClient: streamHTTP,
		Target:     target,
		DryRun:     a.bools["dry-run"],
		Once:       a.bools["once"],
		EnvPrefix:  appconfig.Identity.EnvPrefix,
		BuildPrompt: func(ev wakewatch.DoorbellEvent) string {
			switch ev.Topic {
			case dropapi.WakeTopicIncidents:
				return fmt.Sprintf("PocketContext Drop (%s) reported a new platform incident. Use drop_read (what=\"incidents\", status=\"open\") to inspect open incidents, correlate with nodes/apps/status, and take or escalate the appropriate action.", base)
			case dropapi.WakeTopicSupport:
				return fmt.Sprintf("PocketContext Drop (%s) received a new support ticket or customer reply. Use drop_read (what=\"support_tickets\", all=true, status=\"open\") and drop_read (what=\"support_ticket\", ticket=...) to inspect it, correlate with app status/events, and triage or reply via drop_write.", base)
			default:
				return fmt.Sprintf("PocketContext Drop (%s) rang the admin wake doorbell. Use drop_read (what=\"support_tickets\", all=true, status=\"open\") and drop_read (what=\"incidents\", status=\"open\") to inspect new support tickets or platform incidents.", base)
			}
		},
	}, nil
}

func runDropWatch(a *args) error {
	if rawBase := strings.TrimSpace(a.flags["url"]); rawBase != "" {
		base, err := wakewatch.NormalizeURL(rawBase)
		if err != nil {
			return fail(2, "%v", err)
		}
		opts, err := buildDropWatchOptions(a, base, "", nil)
		if err != nil {
			return err
		}
		if opts.WakeToken == "" {
			return fail(2, "watch with --url needs --wake-token TOKEN (or DROP_WAKE_TOKEN), copied from Drop Admin → Support")
		}
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		return wakewatch.Run(ctx, opts)
	}

	p, err := appconfig.Runtime.Resolve(a.flags["db"])
	if err != nil {
		return fail(2, "%v", err)
	}
	c, err := newOpsClient(p)
	if err != nil {
		return err
	}
	token := strings.TrimSpace(a.flags["wake-token"])
	if token == "" {
		in := dropapi.WakeTokenInput{}
		if raw := strings.TrimSpace(a.flags["topic"]); raw != "" {
			for _, part := range strings.Split(raw, ",") {
				if t := strings.TrimSpace(part); t != "" {
					in.Topics = append(in.Topics, t)
				}
			}
		}
		rawIn, _ := json.Marshal(in)
		res, err := c.Op("wake.token", rawIn, "")
		if err != nil {
			return fmt.Errorf("minting wake token: %w", err)
		}
		if m, ok := res.(map[string]any); ok {
			token, _ = m["token"].(string)
		}
		if token == "" {
			return fail(1, "server returned no wake token")
		}
	}
	streamHTTP := *c.http
	streamHTTP.Timeout = 0
	opts, err := buildDropWatchOptions(a, c.Base, token, &streamHTTP)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return wakewatch.Run(ctx, opts)
}
