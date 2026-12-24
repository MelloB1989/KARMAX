// memfind reads a file of questions from memory with KARMAX_MEMORY_FIND off
// and on, and prints what each read showed as JSON, for measuring the switch.
//
//	memfind -db /path/to/copy/karmax.db -namespace karmax -questions q.txt [-as operator] [-limit 8]
//
// The database must be a copy: the find index is built in it. The GitLoom
// namespace (GITLOOM_API_KEY, GITLOOM_BASE_URL) is only read. Questions are one
// per line; empty lines and lines starting with # are skipped. -as reads for
// the operator, a chat ("chat:<channel>/<account>/<chat>"), or another company
// ("boundary:<name>"); the rule is KARMAX_MEMORY_SCOPES, as in the daemon.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "memfind:", err)
		os.Exit(1)
	}
}

func run() error {
	dbPath := flag.String("db", "", "a copy of the store's database (required)")
	namespace := flag.String("namespace", os.Getenv("KARMAX_MEMORY_NAMESPACE"), "GitLoom namespace (required)")
	questions := flag.String("questions", "", "file of questions, one per line (required)")
	as := flag.String("as", "operator", "who reads: operator, chat:<channel>/<account>/<chat>, boundary:<name>")
	limit := flag.Int("limit", 8, "results a search shows")
	flag.Parse()
	if *dbPath == "" || *namespace == "" || *questions == "" {
		flag.Usage()
		return errors.New("-db, -namespace and -questions are required")
	}
	who, err := asker(*as)
	if err != nil {
		return err
	}
	qs, err := readQuestions(*questions)
	if err != nil {
		return err
	}
	cfg, ok := memory.GitLoomConfigFromEnv(*namespace)
	if !ok {
		return errors.New("GITLOOM_API_KEY is not set")
	}
	cfg.Namespace = *namespace
	db, err := store.New(*dbPath, zap.NewNop())
	if err != nil {
		return err
	}
	defer db.Close()
	start := time.Now()
	reads, err := memory.FindMeasure(context.Background(), db, cfg, memory.ScopesFromEnv(), who, qs, *limit, zap.NewNop())
	if err != nil {
		return err
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(map[string]any{"as": *as, "limit": *limit, "seconds": time.Since(start).Seconds(), "reads": reads})
}

func asker(as string) (memory.Asker, error) {
	switch kind, rest, _ := strings.Cut(as, ":"); kind {
	case "operator":
		return memory.TheOperator, nil
	case "chat":
		p := strings.SplitN(rest, "/", 3)
		if len(p) != 3 {
			return memory.Asker{}, errors.New("-as chat:<channel>/<account>/<chat>")
		}
		return memory.ChatSource(p[0], p[1], p[2], "", "", time.Now()).Asker(), nil
	case "boundary":
		if rest == "" {
			return memory.Asker{}, errors.New("-as boundary:<name>")
		}
		return memory.Asker{Conversation: "boundary:" + rest}, nil
	}
	return memory.Asker{}, fmt.Errorf("-as %q: operator, chat:… or boundary:…", as)
}

func readQuestions(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if q := strings.TrimSpace(sc.Text()); q != "" && !strings.HasPrefix(q, "#") {
			out = append(out, q)
		}
	}
	return out, sc.Err()
}
