// Command compat-record drives one upstream panel of stack/stack.sh and
// writes the fixtures of its dialect, redacts a recording, or compares two.
//
//	compat-record run -dialect pterodactyl -out /raw -node /node
//	compat-record redact -in /raw -out /fixtures
//	compat-record compare -a /first -b /second
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"github.com/halvo/halvo/test/compat/record"
	"github.com/halvo/halvo/test/compat/redact"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := run(ctx, os.Args[1:])
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "compat-record:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: compat-record run|redact|compare [flags]")
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	switch args[0] {
	case "run":
		dialect := flags.String("dialect", "", "pterodactyl or pelican")
		out := flags.String("out", "", "directory for the unredacted fixtures")
		node := flags.String("node", "", "directory shared with the node container")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		return recordOne(ctx, *dialect, *out, *node)
	case "redact":
		in, out := flags.String("in", "", "unredacted fixtures"), flags.String("out", "", "redacted fixtures")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		for _, d := range record.Dialects {
			if _, err := fs.Stat(os.DirFS(*in), d.Dir()); errors.Is(err, fs.ErrNotExist) {
				continue
			}
			log, err := redact.Dir(filepath.Join(*in, d.Dir()), filepath.Join(*out, d.Dir()))
			if err != nil {
				return err
			}
			fmt.Printf("%s: %d files had something to redact\n", d.Dir(), len(log))
		}
		return nil
	case "compare":
		a, b := flags.String("a", "", "first recording"), flags.String("b", "", "second recording")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		diffs, err := record.Compare(*a, *b)
		if err != nil {
			return err
		}
		for _, d := range diffs {
			fmt.Println(d)
		}
		if len(diffs) > 0 {
			return fmt.Errorf("%d differences outside the normalization list", len(diffs))
		}
		fmt.Println("no difference outside the normalization list")
		return nil
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func recordOne(ctx context.Context, name, out, node string) error {
	var d record.Dialect
	for _, one := range record.Dialects {
		if one.String() == name {
			d = one
		}
	}
	if d == 0 || out == "" || node == "" {
		return errors.New("run needs -dialect, -out and -node")
	}
	env := func(k string) string { return os.Getenv(k) }
	vars := map[string]any{
		"user_password":    env("USER_PASSWORD"),
		"db_host_password": env("DB_HOST_PASSWORD"),
		"totp_secret":      env("TOTP_SECRET"),
	}
	vars["key_unknown"] = record.KeyPrefix(d, "app") + strings.Repeat("0", 43)
	vars["key_malformed"] = "not-a-key"
	for _, k := range record.KeyNames() {
		// 16 characters identify the key, the rest is its secret.
		key := record.KeyPrefix(d, k) + env("KEY_"+strings.ToUpper(k))
		if len(key) != 48 {
			return fmt.Errorf("KEY_%s is missing", strings.ToUpper(k))
		}
		vars["key_"+k], vars["keyid_"+k], vars["keytoken_"+k] = key, key[:16], key[16:]
	}
	r := &record.Runner{
		Dialect: d, Out: out, NodeDir: node, Log: os.Stdout, Vars: vars,
		Panel: "http://" + name + ".example.com", Hook: "http://" + name + ".example.com:8099/",
		Target:    ":8080",
		HookToken: env("HOOK_TOKEN"),
		Client: &http.Client{
			Timeout: 2 * time.Minute,
			// A redirect is part of the recorded answer.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	return r.Record(ctx)
}
