// Command txmailsample renders every designed transactional email (+ its variant cases) using the
// exact same renderer the worker uses (internal/platform/transactional). Two modes:
//
//	-out <dir>    write each rendered email to <dir>/<name>[.<variant>].html (for the screenshot harness)
//	-send -to ... send each to real inboxes via Resend (the Phase F real-inbox matrix)
//
// It is an operator tool, NOT part of the running service.
//
// Usage:
//
//	go run ./cmd/txmailsample -out /tmp/tx-emails
//	RESEND_API_KEY=re_... MAIL_FROM="Servd <no-reply@getservd.io>" \
//	  go run ./cmd/txmailsample -send -to feranmidev@gmail.com,devferanmi@gmail.com
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"servd/backend/internal/platform/notify"
	"servd/backend/internal/platform/transactional"
)

func main() {
	var (
		outDir   = flag.String("out", "", "write rendered HTML (+ .txt) to this dir instead of sending")
		send     = flag.Bool("send", false, "send each email to -to via Resend")
		toFlag   = flag.String("to", "", "comma-separated recipients when -send")
		fromFlag = flag.String("from", env("MAIL_FROM", "Servd <no-reply@getservd.io>"), "verified Resend sender")
		provider = flag.String("provider", env("MAIL_PROVIDER", "resend"), "resend | noop")
		pause    = flag.Duration("pause", 700*time.Millisecond, "delay between sends (Resend rate limit)")
		only     = flag.String("only", "", "optional comma-separated template stems to limit to")
	)
	flag.Parse()

	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))

	names := transactional.Names()
	sort.Strings(names)
	if *only != "" {
		names = filterNames(names, splitCSV(*only))
	}

	// Build the full case list: each template's representative sample + any variants.
	type caseItem struct {
		file string // "10-payment-receipt" or "17-guest-receipt.single-item"
		name string // template stem
		data any
	}
	var cases []caseItem
	for _, n := range names {
		if d := transactional.Sample(n); d != nil {
			cases = append(cases, caseItem{file: n, name: n, data: d})
		}
		for suffix, d := range transactional.SampleVariants(n) {
			cases = append(cases, caseItem{file: n + "." + suffix, name: n, data: d})
		}
	}
	sort.Slice(cases, func(i, j int) bool { return cases[i].file < cases[j].file })

	if *outDir != "" {
		if err := os.MkdirAll(*outDir, 0o755); err != nil {
			fatal(err)
		}
		for _, c := range cases {
			r, err := transactional.Render(c.name, c.data)
			if err != nil {
				fatal(fmt.Errorf("render %s: %w", c.file, err))
			}
			if err := os.WriteFile(filepath.Join(*outDir, c.file+".html"), []byte(r.HTML), 0o644); err != nil {
				fatal(err)
			}
			if err := os.WriteFile(filepath.Join(*outDir, c.file+".txt"), []byte(r.Text), 0o644); err != nil {
				fatal(err)
			}
			fmt.Printf("wrote %s.html  (subject: %s)\n", c.file, r.Subject)
		}
		fmt.Printf("\n%d files written to %s\n", len(cases), *outDir)
		return
	}

	if !*send {
		// dry run: just list what would be sent.
		for _, c := range cases {
			r, _ := transactional.Render(c.name, c.data)
			fmt.Printf("%-34s  %s\n", c.file, r.Subject)
		}
		fmt.Println("\n(dry run — pass -out <dir> to write files, or -send -to … to send)")
		return
	}

	recipients := splitCSV(*toFlag)
	if len(recipients) == 0 {
		fatal(fmt.Errorf("-send requires -to"))
	}
	var sender notify.Sender
	key := os.Getenv("RESEND_API_KEY")
	if *provider == "noop" || key == "" {
		log.Warn("no RESEND_API_KEY or provider=noop — printing, not sending")
		sender = notify.NewNoop(log)
	} else {
		sender = notify.NewResend(key)
	}

	ctx := context.Background()
	for _, c := range cases {
		r, err := transactional.Render(c.name, c.data)
		if err != nil {
			fatal(fmt.Errorf("render %s: %w", c.file, err))
		}
		// Prefix the subject with the case name so a human can tell them apart in one inbox.
		subj := "[" + c.file + "] " + r.Subject
		if err := sender.Send(ctx, notify.Email{From: *fromFlag, To: recipients, Subject: subj, HTML: r.HTML, Text: r.Text}); err != nil {
			log.Error("send failed", "case", c.file, "err", err.Error())
			continue
		}
		fmt.Printf("sent %s → %s\n", c.file, strings.Join(recipients, ", "))
		time.Sleep(*pause)
	}
}

func filterNames(all, want []string) []string {
	set := map[string]bool{}
	for _, w := range want {
		set[w] = true
	}
	var out []string
	for _, n := range all {
		if set[n] {
			out = append(out, n)
		}
	}
	return out
}

func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "error:", err)
	os.Exit(1)
}
