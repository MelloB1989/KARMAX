package builtin

import (
	"context"
	"encoding/json"
	"os"
	"regexp"
	"strings"

	"github.com/MelloB1989/karmax/internal/fsscope"
)

// The files named in a CLI's arguments or a tool's input, checked before
// anything is sent (fsscope.OpenToSend).

var (
	fileFlag   = regexp.MustCompile(`(?i)attach|file|media|audio|image|path|upload|input`)
	outputFlag = regexp.MustCompile(`(?i)^-+(o|out|output|out-?dir|out-?file|out-?path|output-?(dir|file|path)|dest|destination|record)$`)
	fileKey    = regexp.MustCompile(`(?i)^(media|media_?path|audio|audio_?path)$`)
)

// outgoingArgs checks every argument that names a file on this machine, and
// hands over a copy of those the program will send when copied is set.
func outgoingArgs(ctx context.Context, args []string, files *fsscope.Outgoing, copied bool) ([]string, error) {
	uploads := false
	for _, a := range args {
		uploads = uploads || a == "upload" || a == "import"
	}
	out := make([]string, 0, len(args))
	flag := ""
	for _, a := range args {
		prefix, val := "", a
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			name, v, joined := strings.Cut(a, "=")
			flag = name
			if !joined {
				if a[1] != '-' && len(a) > 2 && fsscope.IsFile(a[2:]) { // -f/path
					if err := checkOutgoing(ctx, a[2:]); err != nil {
						return nil, err
					}
				}
				out = append(out, a)
				continue
			}
			prefix, val = name+"=", v
		}
		if !outputFlag.MatchString(flag) {
			sent := copied && (fileFlag.MatchString(flag) || flag == "-item" || flag == "--item" || (flag == "" && uploads))
			var err error
			if val, err = outgoingText(ctx, val, files, sent); err != nil {
				return nil, err
			}
		}
		out = append(out, prefix+val)
		flag = ""
	}
	return out, nil
}

// outgoingText is one argument: a path, a JSON value holding some, or a list
// of them, each possibly after "key=" or "@".
func outgoingText(ctx context.Context, val string, files *fsscope.Outgoing, copied bool) (string, error) {
	if fsscope.IsFile(val) {
		return outgoingPath(ctx, val, files, copied)
	}
	var parsed any
	if t := strings.TrimSpace(val); (strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[")) && json.Unmarshal([]byte(t), &parsed) == nil {
		checked, err := outgoingValue(ctx, "", parsed, files, copied)
		if err != nil {
			return "", err
		}
		if !copied {
			return val, nil
		}
		b, err := json.Marshal(checked)
		return string(b), err
	}
	parts := strings.Split(val, ",")
	for i, p := range parts {
		at := strings.LastIndexAny(p, "=@") + 1
		if !fsscope.IsFile(p[at:]) {
			continue
		}
		path, err := outgoingPath(ctx, p[at:], files, copied)
		if err != nil {
			return "", err
		}
		parts[i] = p[:at] + path
	}
	return strings.Join(parts, ","), nil
}

// outgoingValue checks what a tool's input names under a file's key, however
// deep, and returns the input to pass on.
func outgoingValue(ctx context.Context, key string, v any, files *fsscope.Outgoing, copied bool) (any, error) {
	switch x := v.(type) {
	case string:
		if !fileKey.MatchString(key) || strings.TrimSpace(x) == "" {
			return v, nil
		}
		return outgoingPath(ctx, x, files, copied)
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			checked, err := outgoingValue(ctx, k, e, files, copied)
			if err != nil {
				return nil, err
			}
			out[k] = checked
		}
		return out, nil
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			checked, err := outgoingValue(ctx, key, e, files, copied)
			if err != nil {
				return nil, err
			}
			out[i] = checked
		}
		return out, nil
	case []map[string]any:
		out := make([]any, len(x))
		for i, e := range x {
			checked, err := outgoingValue(ctx, key, e, files, copied)
			if err != nil {
				return nil, err
			}
			out[i] = checked
		}
		return out, nil
	}
	return v, nil
}

func outgoingPath(ctx context.Context, path string, files *fsscope.Outgoing, copied bool) (string, error) {
	if copied {
		return files.Add(ctx, path)
	}
	return path, checkOutgoing(ctx, path)
}

func checkOutgoing(ctx context.Context, path string) error {
	var f *os.File
	f, _, err := fsscope.OpenToSend(ctx, path)
	if err == nil {
		f.Close()
	}
	return err
}
