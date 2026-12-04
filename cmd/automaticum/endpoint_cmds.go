package main

import (
	"context"
	"flag"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/mann1x/automaticum/internal/daemon"
	"github.com/mann1x/automaticum/internal/human"
)

// holdPoll is how often a --wait asks the daemon again.
var holdPoll = 2 * time.Second

// endpointControl is `automaticum endpoint pause|resume <endpoint>` (D162):
// every run in flight on the endpoint held before its next model request
// and nothing new started on it, then the server freed by the endpoint's
// on_pause hook; and back: the on_resume hook, the server asked until it
// serves the runs' models, the runs let go. With --wait it returns once
// that is done: exit 0, 1 if a hook or the server failed (the runs stay
// held), 4 when --timeout runs out first.
func endpointControl(verb string) func(context.Context, []string) error {
	return func(ctx context.Context, args []string) error {
		fs := flag.NewFlagSet("endpoint "+verb, flag.ExitOnError)
		_, dial := addClient(fs)
		m := addMutation(fs)
		keep := fs.Bool("keep-model", false, "pause: on an Ollama or xOllama endpoint, leave its models loaded")
		wait := fs.Bool("wait", false, "return once every run is held and the server freed (pause), or the runs let go (resume)")
		timeout := fs.Duration("timeout", 0, "with --wait, give up after this long (exit 4); 0 waits as long as it takes")
		rest := parse(fs, args)
		if len(rest) != 1 {
			return fmt.Errorf("usage: automaticum endpoint %s <endpoint> [--wait] [--timeout D] [--keep-model] [--dry-run] [--idempotency-key K]", verb)
		}
		c, err := dial()
		if err != nil {
			return err
		}
		name := rest[0]
		var out daemon.EndpointControl
		if err := c.do(ctx, "POST", m.on(c, "/v1/endpoints/"+url.PathEscape(name)+"/"+verb), map[string]bool{"keep_model": *keep}, &out); err != nil {
			return err
		}
		if *wait && !*m.dry {
			out, err = waitEndpoint(ctx, c, name, verb, *timeout)
			if out.Endpoint == "" {
				return err
			}
			if c.json {
				if perr := printJSON(out); perr != nil {
					return perr
				}
				return err
			}
			printEndpoint(out, "")
			return err
		}
		if c.json {
			return printJSON(out)
		}
		printEndpoint(out, m.dryNote())
		return nil
	}
}

// waitEndpoint follows an endpoint until its pause or resume is done.
func waitEndpoint(ctx context.Context, c *client, name, verb string, timeout time.Duration) (daemon.EndpointControl, error) {
	var deadline time.Time
	if timeout > 0 {
		deadline = time.Now().Add(timeout)
	}
	for {
		var out daemon.EndpointControl
		if err := c.do(ctx, "GET", "/v1/endpoints/"+url.PathEscape(name), nil, &out); err != nil {
			return out, err
		}
		switch {
		case out.State == "failed":
			return out, exitCode(1)
		case verb == "pause" && out.State == "paused", verb == "resume" && out.State == "running":
			return out, nil
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			return out, exitCode(waitTimeout)
		}
		select {
		case <-ctx.Done():
			return out, ctx.Err()
		case <-time.After(holdPoll):
		}
	}
}

func printEndpoint(out daemon.EndpointControl, note string) {
	line := note + out.Endpoint + ": " + out.State
	switch out.State {
	case "pausing":
		line += "; nothing new starts on it, its runs are held before their next model request, then the server is freed"
	case "paused":
		line += "; nothing starts on it until `automaticum endpoint resume " + out.Endpoint + "`"
	case "resuming":
		line += "; the server is asked until it serves the runs' models, then the runs go on"
	case "running":
		line += "; not paused"
	}
	fmt.Println(line)
	if out.Detail != "" {
		fmt.Println("  " + out.Detail)
	}
	fmt.Printf("  on_pause: %s\n  on_resume: %s\n", out.OnPause, out.OnResume)
	if out.Hook != "" {
		fmt.Println("  last hook: " + strings.ReplaceAll(out.Hook, "\n", "\n    "))
	}
	for _, r := range out.Runs {
		fmt.Printf("  %s on %s: %s\n", r.Run, r.Lane, holdText(r.Held, r.HeldSince, r.Pausing))
	}
}

// holdText says where a run in flight stands with its hold.
func holdText(held bool, since *time.Time, pausing bool) string {
	switch {
	case held && since != nil:
		return "held for " + human.Since(*since) + ", no request open"
	case held:
		return "held, no request open"
	case pausing:
		return "pausing: its request being answered finishes first"
	}
	return "running"
}

// waitHeld waits until each run is held or no longer in flight. A run that
// finished counts as done unless mustHold: then it is exit 5, as a wait on
// a condition that never will hold.
func waitHeld(ctx context.Context, c *client, runs []string, timeout time.Duration, mustHold bool) error {
	var deadline time.Time
	if timeout > 0 {
		deadline = time.Now().Add(timeout)
	}
	left := append([]string(nil), runs...)
	for len(left) > 0 {
		var still []string
		for _, id := range left {
			var v daemon.RunView
			if err := c.do(ctx, "GET", "/v1/runs/"+url.PathEscape(id), nil, &v); err != nil {
				return err
			}
			switch {
			case v.State == "running" && v.Held:
				fmt.Printf("%s: %s\n", id, holdText(true, v.HeldSince, false))
			case v.State == "running":
				still = append(still, id)
			case mustHold:
				fmt.Printf("%s: ended before it was held (%s)\n", id, v.Verdict)
				return exitCode(waitOver)
			default:
				fmt.Printf("%s: no longer in flight (%s)\n", id, v.Verdict)
			}
		}
		left = still
		if len(left) == 0 {
			break
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			fmt.Printf("not held yet: %s\n", strings.Join(left, ", "))
			return exitCode(waitTimeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(holdPoll):
		}
	}
	return nil
}

// abortCost is the line an abort prints: what was lost.
func abortCost(run string, started *time.Time, dry string) string {
	s := dry + run + ": "
	if dry != "" {
		s += "would be "
	}
	s += "aborted"
	if started != nil {
		s += " after " + human.Since(*started)
	}
	return s + "; its work is lost. To free the endpoint and keep the run, `automaticum run pause " + run + "` (or lane pause, endpoint pause)"
}
