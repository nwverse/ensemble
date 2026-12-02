package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/datadir"
	"github.com/nwverse/ensemble/internal/drive"
)

const driveUsage = `usage: personal-agent-club drive <command> [flags]

The Drive bridge in standalone mode: this computer is the data plane (rclone runs here, files are packed and
unpacked here). Writes print their dry run and do nothing until -yes is given.

  list      [-binding ID [-path P]]                        bindings, or one folder of a binding
  bind      -rclone-config FILE -remote NAME [-root-folder-id ID] [-email ADDR] [-yes]
  sync-in   -binding ID -source DIR -target-email ADDR [-yes]
  pull-out  -binding ID -snapshot SNAP [-out DIR] [-yes]
  unbind    -binding ID [-yes]

Common flags: -data DIR (default ~/.personal-agent-club), -space NAME, -rclone PATH ($` + "PERSONAL_AGENT_CLUB_RCLONE" + `).
`

// driveRunner is the rclone the command runs (tests replace it).
var driveRunner = func(bin string) drive.Runner { return drive.CLI{Bin: bin} }

func runDrive(args []string, d deps) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(d.stdout, driveUsage)
		if len(args) == 0 {
			return 2
		}
		return 0
	}
	sub := args[0]
	fs := flag.NewFlagSet("drive "+sub, flag.ContinueOnError)
	fs.SetOutput(d.stderr)
	data := fs.String("data", defaultData(), "data directory")
	space := fs.String("space", core.DefaultSpace, "space")
	rcloneBin := fs.String("rclone", os.Getenv("PERSONAL_AGENT_CLUB_RCLONE"), "rclone program")
	binding := fs.String("binding", "", "binding id (drv_…)")
	path := fs.String("path", "", "folder under the binding's root (list)")
	confFile := fs.String("rclone-config", "", "rclone config file holding the remote (bind)")
	remoteName := fs.String("remote", "", "remote name in that file (bind)")
	folder := fs.String("root-folder-id", "", "Drive folder id (bind; default the remote's root_folder_id)")
	email := fs.String("email", "", "expected Google account (bind)")
	name := fs.String("name", "", "a name for the binding (bind)")
	source := fs.String("source", "", "project directory to send (sync-in)")
	target := fs.String("target-email", "", "e-mail of the account that will read the snapshot (sync-in)")
	snap := fs.String("snapshot", "", "snapshot id (pull-out)")
	out := fs.String("out", "", "where pulled files land (pull-out; default <data>/drive-out)")
	yes := fs.Bool("yes", false, "do it (without it a write only prints its dry run)")
	if code, ok := parse(fs, args[1:]); !ok {
		return code
	}
	if !core.ValidSpace(*space) {
		fmt.Fprintf(d.stderr, "drive: invalid space name %q\n", *space)
		return 2
	}
	dir, err := datadir.Open(*data, "")
	if errors.Is(err, datadir.ErrInUse) {
		fmt.Fprintln(d.stderr, inUse("drive", *data))
		return 1
	}
	if err != nil {
		fmt.Fprintln(d.stderr, "drive:", err)
		return 1
	}
	defer dir.Close()
	st, v, err := dir.OpenSpace(*space)
	if err != nil {
		fmt.Fprintln(d.stderr, "drive:", err)
		return 1
	}
	outRoot := *out
	if outRoot == "" {
		outRoot = filepath.Join(dir.Root(), "drive-out")
	}
	if abs, err := filepath.Abs(outRoot); err == nil {
		outRoot = abs
	}
	b := drive.New(st, v, driveRunner(*rcloneBin), outRoot)
	ctx := d.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	show := func(v any) {
		enc := json.NewEncoder(d.stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(v)
	}
	fail := func(err error) int {
		fmt.Fprintln(d.stderr, "drive "+sub+":", err)
		return 1
	}
	dry := func() int {
		fmt.Fprintln(d.stdout, "dry run only: add -yes to do it")
		return 0
	}
	switch sub {
	case "list":
		if *binding == "" {
			all, err := b.Bindings(ctx)
			if err != nil {
				return fail(err)
			}
			show(map[string]any{"bindings": all})
			return 0
		}
		bd, ents, err := b.List(ctx, *binding, *path)
		if err != nil {
			return fail(err)
		}
		show(map[string]any{"binding": bd, "entries": ents})
		return 0
	case "bind":
		if *confFile == "" || *remoteName == "" {
			return fail(errors.New("-rclone-config and -remote are required"))
		}
		text, err := os.ReadFile(*confFile)
		if err != nil {
			return fail(err)
		}
		in, err := drive.BindFromRcloneConfig(string(text), *remoteName, *folder, *email, *name)
		if err != nil {
			return fail(err)
		}
		fmt.Fprintf(d.stdout, "bind remote [%s] of %s: folder %s, scope %s\n", *remoteName, *confFile, in.RootFolderID, in.Scope)
		if !*yes {
			return dry()
		}
		bd, err := b.Bind(ctx, in)
		if err != nil {
			return fail(err)
		}
		show(bd)
		return 0
	case "sync-in":
		_, plan, err := b.PlanIn(ctx, *binding, *source, *target)
		if err != nil {
			return fail(err)
		}
		show(plan)
		if err := plan.Blocked(); err != nil {
			return fail(err)
		}
		if !*yes {
			return dry()
		}
		s, _, err := b.SyncIn(ctx, *binding, *source, *target)
		if err != nil {
			return fail(err)
		}
		show(map[string]any{"snapshot": s, "drive_refs": []drive.Ref{{BindingID: s.BindingID, Snapshot: s.ID}}})
		return 0
	case "pull-out":
		_, _, pp, err := b.PlanOut(ctx, *binding, *snap)
		if err != nil {
			return fail(err)
		}
		show(pp)
		if err := pp.Blocked(); err != nil {
			return fail(err)
		}
		if err := drive.CheckOutRoot(outRoot); err != nil {
			return fail(err)
		}
		if !*yes {
			return dry()
		}
		res, err := b.PullOut(ctx, *binding, *snap)
		if err != nil {
			return fail(err)
		}
		show(res)
		return 0
	case "unbind":
		bd, err := b.Binding(ctx, *binding)
		if err != nil {
			return fail(err)
		}
		fmt.Fprintf(d.stdout, "unbind %s (%s): the OAuth material is deleted, files on Drive stay\n", bd.ID, bd.Email)
		if !*yes {
			return dry()
		}
		if err := b.Unbind(ctx, bd.ID); err != nil {
			return fail(err)
		}
		return 0
	}
	cmds := []string{"bind", "list", "pull-out", "sync-in", "unbind"}
	sort.Strings(cmds)
	fmt.Fprintf(d.stderr, "drive: unknown command %q (one of %v)\n", sub, cmds)
	return 2
}
