package client

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/pocketcontext-labs/pocketcontext-core/appserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/appconfig"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/buildinfo"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/computeguard"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/privateingress"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/webpush"
)

// args is a small argparse-like parser: flags may appear anywhere.
type args struct {
	pos   []string
	flags map[string]string
	bools map[string]bool
}

// parseArgs accepts the given value flags and boolean flags (without dashes).
func parseArgs(argv []string, values, booleans []string) (*args, error) {
	a := &args{flags: map[string]string{}, bools: map[string]bool{}}
	isValue, isBool := map[string]bool{}, map[string]bool{}
	for _, v := range append(values, "db") {
		isValue[v] = true
	}
	for _, b := range append(booleans, "pretty") {
		isBool[b] = true
	}
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		if arg == "--" {
			a.pos = append(a.pos, argv[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "--") || arg == "-" {
			a.pos = append(a.pos, arg)
			continue
		}
		name, value, hasValue := strings.Cut(arg[2:], "=")
		switch {
		case isBool[name] && !hasValue:
			a.bools[name] = true
		case isValue[name]:
			if !hasValue {
				if i+1 >= len(argv) {
					return nil, fail(2, "--%s needs a value", name)
				}
				i++
				value = argv[i]
			}
			a.flags[name] = value
		default:
			return nil, fail(2, "unknown option --%s", name)
		}
	}
	return a, nil
}

func (a *args) has(name string) bool { _, ok := a.flags[name]; return ok }

func (a *args) need(n int, usage string) error {
	if len(a.pos) != n {
		return fail(2, "usage: drop %s", usage)
	}
	return nil
}

func (a *args) intFlag(name string, fallback int) (int, error) {
	v, ok := a.flags[name]
	if !ok {
		return fallback, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fail(2, "--%s must be a whole number", name)
	}
	return n, nil
}

func readArg(text, what string) ([]byte, error) {
	if text == "-" {
		data, err := io.ReadAll(os.Stdin)
		return data, err
	}
	if text == "" {
		return nil, fail(2, "%s is empty", what)
	}
	return []byte(text), nil
}

// Run executes one command and returns the process exit code.
func Run(argv []string) int {
	if err := run(argv); err != nil {
		var f *Fail
		if errors.As(err, &f) {
			fmt.Fprintln(os.Stderr, "drop: "+f.Message)
			return f.Code
		}
		fmt.Fprintln(os.Stderr, "drop: "+err.Error())
		return 1
	}
	return 0
}

func run(argv []string) error {
	// Global options may precede the command: drop --db PATH COMMAND ...
	var global []string
	for len(argv) > 0 && strings.HasPrefix(argv[0], "--") {
		name, _, hasValue := strings.Cut(argv[0][2:], "=")
		switch {
		case name == "pretty":
			global, argv = append(global, argv[0]), argv[1:]
		case name == "db" && hasValue:
			global, argv = append(global, argv[0]), argv[1:]
		case name == "db" && len(argv) > 1:
			global, argv = append(global, argv[0], argv[1]), argv[2:]
		default:
			goto parsed
		}
	}
parsed:
	if len(argv) > 0 {
		argv = append([]string{argv[0]}, append(global, argv[1:]...)...)
	}
	if len(argv) == 0 || argv[0] == "--help" || argv[0] == "-h" {
		return printHelp("")
	}
	command, rest := argv[0], argv[1:]
	if command == "agent" && len(rest) > 0 && rest[0] == "compute-guard" {
		return computeguard.Run(rest[1:])
	}
	// Help comes before argument parsing, so `COMMAND --help` works for every command.
	if command == "help" {
		if wantsHelp(rest) {
			return printHelp("help")
		}
		topic, err := helpTopic(rest)
		if err != nil {
			return err
		}
		return printHelp(topic)
	}
	if wantsHelp(rest) {
		if _, known := commandHelp[command]; known {
			return printHelp(command)
		}
	}
	if command == "version" || command == "--version" {
		line := "drop " + buildinfo.Version
		if buildinfo.Commit != "" {
			line += " (" + buildinfo.Commit + ")"
		}
		fmt.Println(line)
		return nil
	}
	spec := map[string][2][]string{
		"serve":           {{"domain", "hosted-http-address", "hosted-proxy-header", "hosted-proxy-networks", "fake-aws"}, {"take-over", "headless", "mcp", "hosted", "hosted-init", "hosted-restore"}},
		"stop":            {nil, nil},
		"status":          {nil, nil},
		"skill":           {{"agent", "dir"}, nil},
		"app":             {{"limit", "confirm-slug"}, {"all", "archived"}},
		"secret":          {nil, nil},
		"release":         {{"limit"}, nil},
		"invite":          {{"role", "expires-days", "state", "limit"}, nil},
		"user":            {{"role", "limit"}, {"suspend", "unsuspend"}},
		"op":              {{"idempotency-key"}, nil},
		"node":            {{"host-id", "ec2-instance-id", "private-ip", "limit", "confirm-name", "to", "confirm-node"}, {"dry-run", "emergency", "confirm-fenced"}},
		"place":           {nil, {"clear"}},
		"usage":           {{"requests-a", "requests-b", "bytes-out", "stored-bytes"}, {"reset"}},
		"agent":           {agentValueFlags, nil},
		"private-ingress": {{"listen", "upstream", "app-domain", "control-origin", "wake-socket", "wake-hosts"}, nil},
		"watch":           {watchValueFlags, watchBoolFlags},
		"vapid-keygen":    {{"subject"}, {"env"}},
	}
	s, known := spec[command]
	if !known {
		return fail(2, "unknown command %q; run `drop help`", command)
	}
	a, err := parseArgs(rest, s[0], s[1])
	if err != nil {
		return err
	}
	if command == "private-ingress" {
		if len(a.pos) != 0 || a.has("db") {
			return fail(2, "private-ingress takes only its listener and routing flags")
		}
		return privateingress.RunWithWake(a.flags["listen"], a.flags["upstream"], a.flags["app-domain"], a.flags["control-origin"], a.flags["wake-socket"], a.flags["wake-hosts"])
	}
	if command == "agent" {
		// The node agent never resolves a project.
		return runAgent(a)
	}
	if command == "watch" {
		return runDropWatch(a)
	}
	if command == "vapid-keygen" {
		if len(a.pos) != 0 || a.has("db") {
			return fail(2, "vapid-keygen takes only --subject, --env and --pretty")
		}
		subj := a.flags["subject"]
		if subj == "" {
			subj = webpush.DefaultSubject
		}
		pub, priv, err := webpush.GenerateVAPIDKeys()
		if err != nil {
			return fail(1, "generate VAPID keys: %v", err)
		}
		cfg, err := webpush.ParseConfig(pub, priv, subj)
		if err != nil {
			return fail(2, "%v", err)
		}
		if a.bools["env"] {
			fmt.Printf("%s=%s\n%s=%s\n%s=%s\n",
				webpush.EnvPublicKey, cfg.PublicKey,
				webpush.EnvPrivateKey, cfg.PrivateKey,
				webpush.EnvSubject, cfg.Subject,
			)
			return nil
		}
		Print(map[string]any{
			"public_key":  cfg.PublicKey,
			"private_key": cfg.PrivateKey,
			"subject":     cfg.Subject,
		}, a.bools["pretty"])
		return nil
	}
	pretty := a.bools["pretty"]
	p, err := appconfig.Runtime.Resolve(a.flags["db"])
	if err != nil {
		return fail(2, "%v", err)
	}
	switch command {
	case "serve":
		hosted, err := hostedServeOptions(a)
		if err != nil {
			return err
		}
		listen := hosted.HostedHTTPAddress
		if listen == "" {
			listen = ":80"
		}
		services, err := serveServices(a, listen, os.Getenv)
		if err != nil {
			return err
		}
		dropserver.UseServices(services)
		return appserver.Serve(p, *hosted)
	case "stop":
		if err := appserver.Stop(p); err != nil {
			return fail(1, "%v", err)
		}
		Print(map[string]any{"status": "stopped", "db": p.DB}, pretty)
		return nil
	case "status":
		running, err := appserver.Running(p)
		lease, _ := appserver.ReadLease(p)
		out := map[string]any{"db": p.DB, "url": p.URL(), "running": running, "config": p.ConfigPath, "storage": p.StorageDir(),
			"cache": p.Cache, "log": p.LogFile(), "lease": lease, "conflicts": appserver.Conflicts(p), "version": buildinfo.Version}
		if err != nil {
			out["error"] = err.Error()
		}
		Print(out, pretty)
		return nil
	case "skill":
		return installSkills(p.DB, p.URL(), a.flags["agent"], a.flags["dir"], pretty)
	}
	c, err := newOpsClient(p)
	if err != nil {
		return err
	}
	data, err := runOps(c, command, a)
	if err != nil {
		return err
	}
	Print(data, pretty)
	return nil
}
