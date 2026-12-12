package cli

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/ledger"
)

func ledgerUsage(w io.Writer) {
	fmt.Fprintln(w, `Usage: bsq ledger <subcommand> [flags]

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
	compactEvery := bsq.ResolveInt64Config(0, wd, bsq.EnvLedgerCompactEvery, bsq.DefaultLedgerCompactEvery, os.Getenv)
	fsyncPolicy := bsq.ResolveStringConfig("", wd, bsq.EnvLedgerFsync, bsq.DefaultLedgerFsync, os.Getenv)
	return ledger.Open(ledger.Options{
		Dir:          bsq.ResolveLedgerDir(wd),
		Fsync:        ledger.ParseFsyncPolicy(fsyncPolicy),
		CompactEvery: int(compactEvery),
	})
}

func runLedgerCmd(args []string, stdout, stderr io.Writer) int {
	stdout, stderr = defaultStdio(stdout, stderr)
	if len(args) == 0 {
		ledgerUsage(stderr)
		return 2
	}
	sub, rest := args[0], args[1:]

	switch sub {
	case "tail":
		fs := newFlagSet("ledger tail", stderr)
		workdirFlag := fs.String("workdir", ".", "repository working directory")
		sinceSeqFlag := fs.Uint64("since-seq", 0, "return events with seq > cursor")
		limitFlag := fs.Int("limit", 0, "maximum number of events to return (0 for all)")
		jsonOut := fs.Bool("json", false, "output TailResult as JSON")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		store, _, err := openLedgerStore(*workdirFlag)
		if err != nil {
			return errExit(stderr, "bsq ledger tail", err)
		}
		defer store.Close()

		res, err := store.Tail(*sinceSeqFlag, *limitFlag)
		if err != nil {
			return errExit(stderr, "bsq ledger tail", err)
		}
		if *jsonOut {
			if res.Events == nil {
				res.Events = []ledger.Envelope{}
			}
			return writeJSON(stdout, stderr, "bsq ledger tail", res)
		}
		fmt.Fprintf(stdout, "Ledger tail (last_seq=%d events=%d needs_snapshot=%t)\n", res.LastSeq, len(res.Events), res.NeedsSnapshot)
		for _, ev := range res.Events {
			fmt.Fprintf(stdout, "[#%d %s %s] session=%s task=%s\n", ev.Seq, ev.TS.UTC().Format("2006-01-02T15:04:05Z"), ev.Type, ev.Session, ev.TaskID)
		}
		return 0

	case "snapshot", "compact":
		fs := newFlagSet("ledger "+sub, stderr)
		workdirFlag := fs.String("workdir", ".", "repository working directory")
		jsonOut := fs.Bool("json", false, "output SnapshotState as JSON")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		store, _, err := openLedgerStore(*workdirFlag)
		if err != nil {
			return errExit(stderr, "bsq ledger "+sub, err)
		}
		defer store.Close()

		var snap ledger.SnapshotState
		if sub == "snapshot" {
			snap, err = store.Snapshot()
		} else {
			snap, err = store.Compact()
		}
		if err != nil {
			return errExit(stderr, "bsq ledger "+sub, err)
		}
		if *jsonOut {
			return writeJSON(stdout, stderr, "bsq ledger "+sub, snap)
		}
		if sub == "snapshot" {
			fmt.Fprintf(stdout, "Ledger snapshot (last_seq=%d session=%s wave=%s worktrees=%d mq=%d merged=%d escalations=%d)\n",
				snap.LastSeq, snap.Session, snap.ActiveWave, len(snap.Worktrees), len(snap.MQEnqueued), len(snap.MergedPRs), len(snap.OpenEscalations))
		} else {
			fmt.Fprintf(stdout, "Compacted ledger at seq %d (worktrees=%d mq=%d merged=%d)\n",
				snap.LastSeq, len(snap.Worktrees), len(snap.MQEnqueued), len(snap.MergedPRs))
		}
		return 0

	case "replay":
		fs := newFlagSet("ledger replay", stderr)
		workdirFlag := fs.String("workdir", ".", "repository working directory")
		jsonOut := fs.Bool("json", false, "output replay result as JSON")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		store, repair, err := openLedgerStore(*workdirFlag)
		if err != nil {
			return errExit(stderr, "bsq ledger replay", err)
		}
		defer store.Close()

		snap, events, diags, err := store.Replay()
		if err != nil {
			return errExit(stderr, "bsq ledger replay", err)
		}
		if *jsonOut {
			if events == nil {
				events = []ledger.Envelope{}
			}
			if diags == nil {
				diags = []ledger.Diagnostic{}
			}
			return writeJSON(stdout, stderr, "bsq ledger replay", struct {
				Snapshot    ledger.SnapshotState `json:"snapshot"`
				Events      []ledger.Envelope    `json:"events"`
				Diagnostics []ledger.Diagnostic  `json:"diagnostics"`
				Repair      ledger.RepairReport  `json:"repair"`
			}{Snapshot: snap, Events: events, Diagnostics: diags, Repair: repair})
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
