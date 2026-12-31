// Package toscli wraps the TOS 7 command line (/usr/bin/tos) as a small,
// strictly allowlisted read surface for the agent.
//
// The CLI is the stable contract over TOS's local daemons (web API on
// :8181, StorageManager unix sockets): it speaks JSON (--json) and covers
// system facts the web API never exposed (disk health, temperatures, fan,
// services, shared folders). Only fixed query commands are allowed — the
// agent can never name a subcommand or pass free-form arguments; it picks
// one allowlist key per call. Mutating commands (format, delete, reboot…)
// exist in the CLI but are unreachable from here by construction.
package toscli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// Command is one allowlisted read-only CLI query.
type Command struct {
	Key  string   // what the agent passes (stable id)
	Args []string // exact argv between the binary and --json
	Root bool     // needs root (StorageManager unix sockets): run via sudo -n
	// Filter optionally post-processes stdout (host-side trimming so a
	// single tool result cannot flood the model context).
	Filter func(raw []byte) ([]byte, error)
}

// allow is the whole agent-reachable surface. Everything else in the CLI —
// including every mutating action — is unreachable by construction.
var allow = []Command{
	{Key: "info", Args: []string{"info"}},
	{Key: "fan status", Args: []string{"fan", "status"}},
	{Key: "user list", Args: []string{"user", "list"}},
	{Key: "shared-folder list", Args: []string{"shared-folder", "list"}},
	{Key: "service list", Args: []string{"service", "list"}},
	{Key: "app list", Args: []string{"app", "list"}, Filter: filterInstalledApps},
	{Key: "ssh status", Args: []string{"ssh", "status"}},
	{Key: "log view", Args: []string{"log", "view", "--lines", "50"}},
	// StorageManager queries need root for /var/run/socks/storage.sock and
	// the network-manage socket; the deb's sudoers drop-in allows exactly
	// these argvs NOPASSWD (docs/tos-cli.md).
	{Key: "disk list", Args: []string{"disk", "list"}, Root: true},
	{Key: "volume list", Args: []string{"volume", "list"}, Root: true},
	{Key: "storage info", Args: []string{"storage", "info"}, Root: true},
	{Key: "array list", Args: []string{"array", "list"}, Root: true},
	{Key: "network info", Args: []string{"network", "info"}, Root: true},
}

// filterInstalledApps drops the app-store catalog (≈250 KB of entries the
// model never needs) and keeps the installed inventory only.
func filterInstalledApps(raw []byte) ([]byte, error) {
	var apps []map[string]any
	if err := json.Unmarshal(raw, &apps); err != nil {
		return raw, nil // unexpected shape: pass through, the agent can cope
	}
	kept := make([]map[string]any, 0, len(apps))
	for _, app := range apps {
		// catalog rows always carry "not installed" (observed CLI output);
		// anything else — including a missing status — stays visible
		if status, _ := app["status"].(string); status != "not installed" {
			kept = append(kept, app)
		}
	}
	return json.Marshal(kept)
}

// Lookup resolves an allowlist key.
func Lookup(key string) (Command, bool) {
	for _, c := range allow {
		if c.Key == key {
			return c, true
		}
	}
	return Command{}, false
}

// Keys returns every allowlist key (settings/health surfaces).
func Keys() []string {
	out := make([]string, 0, len(allow))
	for _, c := range allow {
		out = append(out, c.Key)
	}
	return out
}

const (
	// Bin is the TOS CLI the deb expects on TOS 7 units.
	Bin = "/usr/bin/tos"
	// Timeout bounds one CLI run; the queries are local daemon reads.
	Timeout = 30 * time.Second
	// MaxOutput caps stdout so one result cannot flood the model context.
	MaxOutput = 512 * 1024
)

// ErrNotConfigured reports a missing CLI binary (non-TOS7 unit).
type NotConfiguredError struct{ Bin string }

func (e *NotConfiguredError) Error() string {
	return "TOS CLI 未找到（" + e.Bin + "）：本工具仅在 TOS 7 系统上可用"
}

// Run executes one allowlisted command. Credentials reach the CLI through
// the host environment (TOS_USER/TOS_PASS, kept across sudo by the
// sudoers env_keep rule) or its cached session — this package never sees
// or logs them.
func Run(ctx context.Context, c Command) ([]byte, error) {
	if _, err := os.Stat(Bin); err != nil {
		return nil, &NotConfiguredError{Bin: Bin}
	}
	runCtx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()

	argv := []string{Bin}
	argv = append(argv, c.Args...)
	argv = append(argv, "--json")
	if c.Root {
		// -n: fail instead of prompting; the sudoers drop-in decides
		// exactly which argvs may run passwordless.
		argv = append([]string{"sudo", "-n"}, argv...)
	}
	cmd := exec.CommandContext(runCtx, argv[0], argv[1:]...) //nolint:gosec // fixed argv from the allowlist
	var stdout, stderr bytes.Buffer
	stdout.Grow(64 * 1024)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := bytes.TrimSpace(stderr.Bytes())
		if msg == nil {
			msg = []byte(err.Error())
		}
		return nil, fmt.Errorf("%s", hint(string(msg)))
	}
	if stdout.Len() > MaxOutput {
		return nil, fmt.Errorf("输出超过 %d KB，已拒绝", MaxOutput/1024)
	}
	out := stdout.Bytes()
	if !json.Valid(bytes.TrimSpace(out)) {
		return nil, fmt.Errorf("CLI 返回了非 JSON 输出: %.200s", bytes.TrimSpace(out))
	}
	if c.Filter != nil {
		return c.Filter(bytes.TrimSpace(out))
	}
	return bytes.TrimSpace(out), nil
}

// hint turns raw CLI failures into actionable Chinese messages.
func hint(stderr string) string {
	switch {
	case strings.Contains(stderr, "sudo"):
		return "该查询需要 root（StorageManager）：请在 NAS 上安装 pagent 的只读 sudoers 规则（见 docs/tos-cli.md）"
	case strings.Contains(stderr, "TOS_USER and TOS_PASS required"):
		return "TOS CLI 未登录：请在 NAS 上以 pagent 账号执行一次 tos login，或在 pagent.env 配置 TOS_CLI_USER/TOS_CLI_PASS"
	case strings.Contains(stderr, "Permission denied"):
		return "TOS CLI 权限不足：" + stderr
	}
	return "TOS CLI 调用失败：" + stderr
}
