package authz

import (
	"strings"
)

// CmdClass buckets a shell command by what it can do. Unknown commands
// classify as exec (fail-closed: review SEC-9).
type CmdClass string

const (
	CmdRead    CmdClass = "read"
	CmdWrite   CmdClass = "write"
	CmdExec    CmdClass = "exec"
	CmdUnknown CmdClass = "unknown"
)

// readBinaries never mutate state by themselves (the first token of a
// pipeline segment). conservative additions require review.
var readBinaries = map[string]bool{
	"ls": true, "cat": true, "head": true, "tail": true, "find": true,
	"grep": true, "egrep": true, "fgrep": true, "rg": true, "du": true,
	"df": true, "stat": true, "file": true, "tree": true, "wc": true,
	"which": true, "whoami": true, "id": true, "uname": true, "date": true,
	"ps": true, "free": true, "uptime": true, "hostname": true,
	"sha256sum": true, "md5sum": true, "readlink": true, "realpath": true,
	"basename": true, "dirname": true, "ip": true, "ss": true,
}

// writeBinaries mutate or destroy state wherever they appear.
var writeBinaries = map[string]bool{
	"rm": true, "rmdir": true, "mv": true, "cp": true, "install": true,
	"mkdir": true, "touch": true, "chmod": true, "chown": true,
	"chgrp": true, "ln": true, "dd": true, "truncate": true, "shred": true,
	"sed": true, "tee": true, "mkfs": true, "sync": true, "curl": true,
	"wget": true, "systemctl": true, "kill": true, "pkill": true,
	"killall": true, "shutdown": true, "reboot": true, "mount": true,
	"umount": true, "useradd": true, "userdel": true, "usermod": true,
}

// ClassifyCommand buckets a shell command line. Rules:
//   - any redirection (>, >>) makes it write
//   - a write binary anywhere in a pipeline makes it write
//   - otherwise, if every segment's first binary is a known reader: read
//   - known non-read, non-write binaries, or anything unrecognized: exec
//
// Shell semantics are approximated on purpose — this classifier feeds
// policy rules, not a sandbox (SEC-12 keeps bash restricted regardless).
func ClassifyCommand(cmd string) CmdClass {
	line := strings.TrimSpace(cmd)
	if line == "" {
		return CmdUnknown
	}
	if strings.ContainsAny(line, "><") {
		// >, >>, < and here-doc markers imply writes or at minimum fd games
		return CmdWrite
	}
	allRead := true
	sawBinary := false
	for _, seg := range splitPipeline(line) {
		tok := firstToken(seg)
		if tok == "" {
			continue
		}
		sawBinary = true
		if writeBinaries[tok] {
			return CmdWrite
		}
		if !readBinaries[tok] {
			allRead = false
		}
	}
	if !sawBinary {
		return CmdUnknown
	}
	if allRead {
		return CmdRead
	}
	return CmdExec
}

// splitPipeline splits on |, ||, && and ; without touching quoted text.
func splitPipeline(line string) []string {
	var segs []string
	var cur strings.Builder
	var quote rune
	for _, r := range line {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			}
			cur.WriteRune(r)
		case r == '"' || r == '\'':
			quote = r
			cur.WriteRune(r)
		case r == '|' || r == ';' || r == '&':
			segs = append(segs, cur.String())
			cur.Reset()
		default:
			cur.WriteRune(r)
		}
	}
	segs = append(segs, cur.String())
	return segs
}

func firstToken(seg string) string {
	seg = strings.TrimSpace(seg)
	// strip leading env assignments (FOO=bar cmd …)
	for {
		i := strings.IndexByte(seg, '=')
		sp := strings.IndexByte(seg, ' ')
		if i > 0 && (sp < 0 || i < sp) && !strings.HasPrefix(seg, "/") {
			if sp < 0 {
				return seg
			}
			seg = strings.TrimSpace(seg[sp+1:])
			continue
		}
		break
	}
	if i := strings.IndexAny(seg, " \t"); i >= 0 {
		seg = seg[:i]
	}
	return strings.TrimSuffix(strings.TrimPrefix(seg, "("), ")")
}
