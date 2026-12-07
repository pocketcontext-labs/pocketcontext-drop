package agent

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/appspec"
)

// developerLogTail reads up to 1024 bytes of stdout/stderr from NibRunner's
// per-app tenant log JSONL for the matching deployment of a developer-private
// app, stripping control characters and redacting any resolved app secrets.
func developerLogTail(dir, app, deployment string, secretValues []string) string {
	if !appspec.AppIDPattern.MatchString(app) || !appspec.DeploymentIDOK(app, deployment) {
		return ""
	}
	file, err := os.OpenFile(filepath.Join(dir, app+".jsonl"), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return ""
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	start := max(int64(0), info.Size()-16384)
	data, err := io.ReadAll(io.NewSectionReader(file, start, info.Size()-start))
	if err != nil {
		return ""
	}
	var tail strings.Builder
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		var entry struct{ AppID, DeploymentID, Kind, Stream, Text string }
		if json.Unmarshal(line, &entry) != nil || entry.AppID != app || entry.DeploymentID != deployment {
			continue
		}
		if entry.Kind != "data" || (entry.Stream != "stdout" && entry.Stream != "stderr") {
			continue
		}
		tail.WriteString(entry.Stream)
		tail.WriteString(": ")
		tail.WriteString(strings.Map(func(r rune) rune {
			if unicode.IsControl(r) && r != '\n' && r != '\t' {
				return -1
			}
			return r
		}, entry.Text))
		if !strings.HasSuffix(entry.Text, "\n") {
			tail.WriteByte('\n')
		}
	}
	result := redactSecretValues(tail.String(), secretValues)
	if len(result) > 1024 {
		result = result[len(result)-1024:]
		for !utf8.ValidString(result) {
			result = result[1:]
		}
	}
	return result
}

func redactSecretValues(text string, values []string) string {
	if text == "" || len(values) == 0 {
		return text
	}
	for _, v := range values {
		if len(v) < 4 {
			continue
		}
		text = strings.ReplaceAll(text, v, "[redacted]")
	}
	return text
}
