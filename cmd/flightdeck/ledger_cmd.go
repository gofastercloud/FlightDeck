package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/gofastercloud/FlightDeck/internal/flightdeck"
	"github.com/gofastercloud/FlightDeck/internal/ledger"
)

func ledgerUsage(w io.Writer) {
	fmt.Fprintln(w, `Usage: flightdeck ledger <subcommand> [flags]

Subcommands:
  tail      Read events after a sequence cursor (--workdir <dir>, --since-seq <N>, --limit <K>, --json)
  snapshot  Show materialised ledger snapshot (--workdir <dir>, --json)
  compact   Compact ledger.jsonl into ledger.snapshot.json (--workdir <dir>, --json)
  replay    Replay snapshot and ledger events (--workdir <dir>, --json)`)
}

func openLedgerStore(workdir string) (*ledger.Store, ledger.RepairReport, error) {
	wd := strings.TrimSpace(workdir)
	if wd == "" {
		wd = "."
	}
	compactEvery := flightdeck.ResolveInt64Config(0, wd, flightdeck.EnvLedgerCompactEvery, flightdeck.DefaultLedgerCompactEvery, os.Getenv)
	fsyncPolicy := flightdeck.ResolveStringConfig("", wd, flightdeck.EnvLedgerFsync, flightdeck.DefaultLedgerFsync, os.Getenv)
	return ledger.Open(ledger.Options{
		Dir:          filepath.Join(wd, ".flightdeck"),
		Fsync:        ledger.ParseFsyncPolicy(fsyncPolicy),
		CompactEvery: int(compactEvery),
	})
}

func runLedgerCmd(args []string, stdout, stderr io.Writer) int {
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	if len(args) == 0 {
		ledgerUsage(stderr)
		return 2
	}

	sub := args[0]
	rest := args[1:]

	switch sub {
	case "tail":
		fs := flag.NewFlagSet("ledger tail", flag.ContinueOnError)
		fs.SetOutput(stderr)
		workdirFlag := fs.String("workdir", ".", "repository working directory")
		sinceSeqFlag := fs.Uint64("since-seq", 0, "return events with seq > cursor")
		limitFlag := fs.Int("limit", 0, "maximum number of events to return (0 for all)")
		jsonOut := fs.Bool("json", false, "output TailResult as JSON")
		if err := fs.Parse(rest); err != nil {
			return 2
		}

		store, _, err := openLedgerStore(*workdirFlag)
		if err != nil {
			fmt.Fprintf(stderr, "flightdeck ledger tail: %v\n", err)
			return 1
		}
		defer store.Close()

		res, err := store.Tail(*sinceSeqFlag, *limitFlag)
		if err != nil {
			fmt.Fprintf(stderr, "flightdeck ledger tail: %v\n", err)
			return 1
		}
		if *jsonOut {
			if res.Events == nil {
				res.Events = []ledger.Envelope{}
			}
			return writeJSON(stdout, stderr, "flightdeck ledger tail", res)
		}
		fmt.Fprintf(stdout, "Ledger tail (last_seq=%d events=%d needs_snapshot=%t)\n",
			res.LastSeq, len(res.Events), res.NeedsSnapshot)
		for _, ev := range res.Events {
			fmt.Fprintf(stdout, "[#%d %s %s] session=%s task=%s\n",
				ev.Seq, ev.TS.UTC().Format("2006-01-02T15:04:05Z"), ev.Type, ev.Session, ev.TaskID)
		}
		return 0

	case "snapshot":
		fs := flag.NewFlagSet("ledger snapshot", flag.ContinueOnError)
		fs.SetOutput(stderr)
		workdirFlag := fs.String("workdir", ".", "repository working directory")
		jsonOut := fs.Bool("json", false, "output SnapshotState as JSON")
		if err := fs.Parse(rest); err != nil {
			return 2
		}

		store, _, err := openLedgerStore(*workdirFlag)
		if err != nil {
			fmt.Fprintf(stderr, "flightdeck ledger snapshot: %v\n", err)
			return 1
		}
		defer store.Close()

		snap, err := store.Snapshot()
		if err != nil {
			fmt.Fprintf(stderr, "flightdeck ledger snapshot: %v\n", err)
			return 1
		}
		if *jsonOut {
			return writeJSON(stdout, stderr, "flightdeck ledger snapshot", snap)
		}
		fmt.Fprintf(stdout, "Ledger snapshot (last_seq=%d session=%s wave=%s worktrees=%d mq=%d merged=%d escalations=%d)\n",
			snap.LastSeq, snap.Session, snap.ActiveWave, len(snap.Worktrees), len(snap.MQEnqueued), len(snap.MergedPRs), len(snap.OpenEscalations))
		return 0

	case "compact":
		fs := flag.NewFlagSet("ledger compact", flag.ContinueOnError)
		fs.SetOutput(stderr)
		workdirFlag := fs.String("workdir", ".", "repository working directory")
		jsonOut := fs.Bool("json", false, "output compacted SnapshotState as JSON")
		if err := fs.Parse(rest); err != nil {
			return 2
		}

		store, _, err := openLedgerStore(*workdirFlag)
		if err != nil {
			fmt.Fprintf(stderr, "flightdeck ledger compact: %v\n", err)
			return 1
		}
		defer store.Close()

		snap, err := store.Compact()
		if err != nil {
			fmt.Fprintf(stderr, "flightdeck ledger compact: %v\n", err)
			return 1
		}
		if *jsonOut {
			return writeJSON(stdout, stderr, "flightdeck ledger compact", snap)
		}
		fmt.Fprintf(stdout, "Compacted ledger at seq %d (worktrees=%d mq=%d merged=%d)\n",
			snap.LastSeq, len(snap.Worktrees), len(snap.MQEnqueued), len(snap.MergedPRs))
		return 0

	case "replay":
		fs := flag.NewFlagSet("ledger replay", flag.ContinueOnError)
		fs.SetOutput(stderr)
		workdirFlag := fs.String("workdir", ".", "repository working directory")
		jsonOut := fs.Bool("json", false, "output replay result as JSON")
		if err := fs.Parse(rest); err != nil {
			return 2
		}

		store, repair, err := openLedgerStore(*workdirFlag)
		if err != nil {
			fmt.Fprintf(stderr, "flightdeck ledger replay: %v\n", err)
			return 1
		}
		defer store.Close()

		snap, events, diags, err := store.Replay()
		if err != nil {
			fmt.Fprintf(stderr, "flightdeck ledger replay: %v\n", err)
			return 1
		}
		if *jsonOut {
			if events == nil {
				events = []ledger.Envelope{}
			}
			if diags == nil {
				diags = []ledger.Diagnostic{}
			}
			payload := struct {
				Snapshot    ledger.SnapshotState `json:"snapshot"`
				Events      []ledger.Envelope    `json:"events"`
				Diagnostics []ledger.Diagnostic  `json:"diagnostics"`
				Repair      ledger.RepairReport  `json:"repair"`
			}{
				Snapshot:    snap,
				Events:      events,
				Diagnostics: diags,
				Repair:      repair,
			}
			return writeJSON(stdout, stderr, "flightdeck ledger replay", payload)
		}
		fmt.Fprintf(stdout, "Replayed ledger (last_seq=%d events=%d diagnostics=%d repaired=%t)\n",
			snap.LastSeq, len(events), len(diags), repair.Repaired)
		return 0

	case "-h", "--help", "help":
		ledgerUsage(stderr)
		return 0

	default:
		fmt.Fprintf(stderr, "unknown ledger subcommand %q\n", sub)
		ledgerUsage(stderr)
		return 2
	}
}

func writeJSON(stdout, stderr io.Writer, label string, v any) int {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", label, err)
		return 1
	}
	fmt.Fprintln(stdout, string(data))
	return 0
}
