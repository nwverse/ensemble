package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/datadir"
	"github.com/nwverse/ensemble/internal/mcpgw"
)

// doctor is a read-only self-check of a reverse MCP gateway deployment: the data directory and mcp-gateway.db's
// owners and modes, the database's integrity and schema version, the file system it lives on, the gateway's heartbeat,
// the issuer and the MCP endpoints (/mcp, the read-only /mcp/ro, ?profile=compact) (and, with -probe, a live GET of
// their protected-resource metadata), this computer's Tailscale Funnel and
// the read-only GitHub token file. It never writes: the database is opened read-only (immutable when its -wal or -shm
// file is missing, so not even those are created), never migrated, and never opened as root; Tailscale is only asked
// for its status; the token is read to check its form and dropped, never printed.

// doctorStatus is one check's verdict.
type doctorStatus string

const (
	doctorOK   doctorStatus = "ok"
	doctorWarn doctorStatus = "warn"
	doctorFail doctorStatus = "fail"
)

// doctorCheck is one line of the report. Summary and Fix never hold a token, a hash or a pairing code.
type doctorCheck struct {
	ID      string       `json:"id"`
	Status  doctorStatus `json:"status"`
	Summary string       `json:"summary"`
	Fix     string       `json:"fix,omitempty"`
}

// doctorReport is the whole report (-json prints it as is).
type doctorReport struct {
	Version  string        `json:"version"`
	Data     string        `json:"data"`
	Space    string        `json:"space"`
	Status   doctorStatus  `json:"status"`
	ExitCode int           `json:"exit_code"`
	Counts   doctorCounts  `json:"counts"`
	Checks   []doctorCheck `json:"checks"`
}

type doctorCounts struct {
	OK   int `json:"ok"`
	Warn int `json:"warn"`
	Fail int `json:"fail"`
}

// doctorEnv is what the checks take from the computer; tests replace parts of it.
type doctorEnv struct {
	// lstat is os.Lstat with the POSIX owner (hasOwner false where there is none).
	lstat func(path string) (fi os.FileInfo, uid uint32, hasOwner bool, err error)
	// euid is the effective user (ok false where there is none).
	euid func() (uint32, bool)
	// fsType names the file system holding a path.
	fsType func(path string) (string, error)
	now    func() time.Time
	// tailscale is asked for its status only (never FunnelOn / FunnelOff).
	tailscale mcpgw.Tailscale
	// client makes the -probe GET.
	client *http.Client
	// checkToken validates the token file; the token itself is dropped.
	checkToken func(path, data string) error
}

func defaultDoctorEnv() doctorEnv {
	return doctorEnv{
		lstat:     lstatOwner,
		euid:      currentEUID,
		fsType:    statFSType,
		now:       time.Now,
		tailscale: mcpgw.TailscaleCLI{},
		client: &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		checkToken: func(path, data string) error {
			_, err := mcpgw.LoadGitHubTokenFile(path, data)
			return err
		},
	}
}

// finish counts the verdicts and sets the exit code: 0 all ok, 1 warnings only, 2 any failure.
func (r *doctorReport) finish() {
	r.Counts = doctorCounts{}
	for _, c := range r.Checks {
		switch c.Status {
		case doctorOK:
			r.Counts.OK++
		case doctorWarn:
			r.Counts.Warn++
		default:
			r.Counts.Fail++
		}
	}
	switch {
	case r.Counts.Fail > 0:
		r.Status, r.ExitCode = doctorFail, 2
	case r.Counts.Warn > 0:
		r.Status, r.ExitCode = doctorWarn, 1
	default:
		r.Status, r.ExitCode = doctorOK, 0
	}
}

func (r *doctorReport) add(id string, st doctorStatus, summary, fix string) {
	r.Checks = append(r.Checks, doctorCheck{ID: id, Status: st, Summary: summary, Fix: fix})
}

func runDoctor(args []string, d deps) int { return runDoctorWith(args, d, defaultDoctorEnv()) }

func runDoctorWith(args []string, d deps, env doctorEnv) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(d.stderr)
	data := fs.String("data", defaultData(), "data directory the gateway runs on (under Persona: the extension's data directory)")
	space := fs.String("space", core.DefaultSpace, "space whose accounts may pair (as given to mcp-gateway)")
	issuer := fs.String("issuer", "", "the gateway's public issuer to check (as given to mcp-gateway; default: the one in its heartbeat, if any)")
	listen := fs.String("listen", "127.0.0.1:8790", "the gateway's -listen address (the local target a Tailscale Funnel would publish)")
	tokenFile := fs.String("github-ro-token-file", "", "the gateway's read-only GitHub token file to check (never printed)")
	probe := fs.Bool("probe", false, "also GET <issuer>/.well-known/oauth-protected-resource over the network (read-only; 404 while the pairing window is closed is the expected, safe answer)")
	asJSON := fs.Bool("json", false, "print the report as JSON")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), "Usage: personal-agent-club doctor [flags]\n\nA read-only self-check of the reverse MCP gateway's deployment. Exit code 0: all ok, 1: warnings, 2: failures.\n\n")
		fs.PrintDefaults()
	}
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(d.stderr, "doctor: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	dir := *data
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	rep := &doctorReport{Version: version, Data: dir, Space: *space}
	dc := &doctorRun{env: env, rep: rep, data: dir}
	defer func() {
		if dc.db != nil {
			_ = dc.db.Close()
		}
	}()
	dc.checkUser()
	dirOK := dc.checkDataDir()
	if dirOK {
		dc.checkPath("staging-dir", filepath.Join(dir, mcpgw.StagingDirName), true, false, "created when the first artifact arrives")
		dc.checkDBFiles()
	}
	dc.checkFileSystem()
	dc.checkDatabase()
	dc.checkSpace(*space)
	iss := dc.checkIssuer(*issuer)
	dc.checkEndpoints(iss)
	if *probe {
		dc.probeIssuer(d.ctx, iss)
	}
	dc.checkFunnel(d.ctx, *listen)
	dc.checkToken(*tokenFile, dirOK)
	rep.finish()
	if *asJSON {
		enc := json.NewEncoder(d.stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rep)
	} else {
		printDoctor(d.stdout, rep)
	}
	return rep.ExitCode
}

// doctorRun carries what one run found so far.
type doctorRun struct {
	env  doctorEnv
	rep  *doctorReport
	data string

	euid    uint32
	hasEUID bool
	// dbExists, walExists, shmExists: mcp-gateway.db and its WAL files.
	dbExists, walExists, shmExists bool
	// db is the read-only database (nil when it could not or must not be opened).
	db *sql.DB
	// meta is the gateway's heartbeat row (metaOK false when there is none).
	meta   mcpgw.GatewayMeta
	metaOK bool
}

func (c *doctorRun) checkUser() {
	c.euid, c.hasEUID = c.env.euid()
	switch {
	case !c.hasEUID:
		c.rep.add("run-as", doctorOK, "no POSIX user on this platform: owner checks skipped", "")
	case c.euid == 0:
		c.rep.add("run-as", doctorFail, "running as root (uid 0): the database is not opened, so its checks are skipped",
			"run doctor, mcp-gateway and mcp-pair as the same user as personad, without sudo")
	default:
		c.rep.add("run-as", doctorOK, fmt.Sprintf("running as uid %d", c.euid), "")
	}
}

// ownerProblem is ownerMismatch's rule (dataowner_unix.go) for one path, with a fix.
func (c *doctorRun) ownerProblem(path string, uid uint32, hasOwner bool) (summary, fix string, bad bool) {
	if !hasOwner || !c.hasEUID {
		return "", "", false
	}
	switch {
	case c.euid == 0 && uid != 0:
		return fmt.Sprintf("owned by uid %d but checked as root", uid), "do not use sudo: run as the owner (uid " + fmt.Sprint(uid) + ")", true
	case uid == 0 && c.euid != 0:
		return "owned by root (left behind by a sudo run?): the gateway or the extension will hit SQLITE_READONLY / EACCES",
			fmt.Sprintf("sudo chown -R %d %s (back to the user that runs personad)", c.euid, shellQuote(path)), true
	case uid != c.euid:
		return fmt.Sprintf("owned by uid %d, not the current user (uid %d)", uid, c.euid),
			"run as the same user as personad (the data directory's owner), or chown it to that user", true
	}
	return "", "", false
}

func (c *doctorRun) checkDataDir() bool {
	fi, uid, has, err := c.env.lstat(c.data)
	if errors.Is(err, fs.ErrNotExist) {
		c.rep.add("data-dir", doctorFail, c.data+" does not exist",
			"pass -data <extension data folder> (the folder mcp-gateway runs with)")
		return false
	}
	if err != nil {
		c.rep.add("data-dir", doctorFail, fmt.Sprintf("%s: %v", c.data, err), "")
		return false
	}
	note := ""
	if fi.Mode()&os.ModeSymlink != 0 {
		real, rerr := filepath.EvalSymlinks(c.data)
		if rerr != nil {
			c.rep.add("data-dir", doctorFail, c.data+" is a dangling symbolic link", "point -data at the real folder")
			return false
		}
		note = " (a link to " + real + ")"
		c.data = real
		if fi, uid, has, err = c.env.lstat(real); err != nil {
			c.rep.add("data-dir", doctorFail, fmt.Sprintf("%s: %v", real, err), "")
			return false
		}
	}
	if !fi.IsDir() {
		c.rep.add("data-dir", doctorFail, c.data+" is not a directory", "pass -data <extension data folder>")
		return false
	}
	c.verdict("data-dir", c.data+note, fi, uid, has, true)
	return true
}

// checkPath checks one file or directory's owner and mode; a missing one is ok unless required.
func (c *doctorRun) checkPath(id, path string, isDir, required bool, absent string) bool {
	fi, uid, has, err := c.env.lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		if required {
			c.rep.add(id, doctorWarn, filepath.Base(path)+" does not exist: no gateway has run on this data directory yet",
				"start mcp-gateway with this -data once (or check -data points at the extension's data folder)")
		} else {
			c.rep.add(id, doctorOK, filepath.Base(path)+" not present ("+absent+")", "")
		}
		return false
	}
	if err != nil {
		c.rep.add(id, doctorFail, fmt.Sprintf("%s: %v", path, err), "")
		return false
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		c.rep.add(id, doctorFail, path+" is a symbolic link", "replace it with the real file or folder (SQLite and the sandbox need one path)")
		return true
	}
	if isDir != fi.IsDir() {
		c.rep.add(id, doctorFail, path+" has the wrong type", "")
		return true
	}
	c.verdict(id, path, fi, uid, has, isDir)
	return true
}

// verdict records owner and mode findings for an existing path: group/other write is a failure, read a warning.
func (c *doctorRun) verdict(id, path string, fi os.FileInfo, uid uint32, has, isDir bool) {
	perm := fi.Mode().Perm()
	want, chmod := os.FileMode(0o600), "chmod 600 "
	if isDir {
		want, chmod = 0o700, "chmod 700 "
	}
	if s, fix, bad := c.ownerProblem(path, uid, has); bad {
		c.rep.add(id, doctorFail, fmt.Sprintf("%s (mode %04o): %s", path, perm, s), fix)
		return
	}
	switch {
	case perm&0o022 != 0:
		c.rep.add(id, doctorFail, fmt.Sprintf("%s: mode %04o lets group or others write", path, perm), chmod+shellQuote(path))
	case perm&0o055 != 0:
		c.rep.add(id, doctorWarn, fmt.Sprintf("%s: mode %04o lets group or others read (want %04o)", path, perm, want), chmod+shellQuote(path))
	default:
		c.rep.add(id, doctorOK, fmt.Sprintf("%s: mode %04o, owner ok", path, perm), "")
	}
}

func (c *doctorRun) checkDBFiles() {
	base := filepath.Join(c.data, mcpgw.DBName)
	const closed = "normal while no process has the database open"
	c.dbExists = c.checkPath("db-file", base, false, true, "")
	c.walExists = c.checkPath("db-wal", base+"-wal", false, false, closed)
	c.shmExists = c.checkPath("db-shm", base+"-shm", false, false, closed)
}

// networkFS are file systems SQLite WAL cannot run on (no working byte-range locks / shared-memory index across hosts).
var networkFS = map[string]bool{"nfs": true, "nfs4": true, "smb": true, "smb2": true, "smbfs": true, "cifs": true,
	"afpfs": true, "webdav": true, "afs": true, "ceph": true, "gpfs": true, "lustre": true}

// syncedFS are FUSE and VM shared-folder file systems: often a sync client or a host share with weak locking.
var syncedFS = map[string]bool{"fuse": true, "fuseblk": true, "macfuse": true, "osxfuse": true, "fusefs": true,
	"9p": true, "virtiofs": true, "vboxsf": true, "prl_fs": true}

// syncedPaths are folders sync clients own.
var syncedPaths = []string{"/Dropbox", "/OneDrive", "/Google Drive", "/GoogleDrive", "/Library/Mobile Documents",
	"/Library/CloudStorage", "/iCloud Drive", "/Nextcloud", "/ownCloud", "/Seafile", "/pCloud"}

func (c *doctorRun) checkFileSystem() {
	p := c.data
	for {
		if _, _, _, err := c.env.lstat(p); err == nil {
			break
		}
		parent := filepath.Dir(p)
		if parent == p {
			break
		}
		p = parent
	}
	name, err := c.env.fsType(p)
	if err != nil {
		c.rep.add("filesystem", doctorWarn, "file system type unknown: "+err.Error(),
			"make sure the data directory is on a local disk (not NFS, SMB/CIFS or a synced folder)")
		return
	}
	for _, s := range syncedPaths {
		if strings.Contains(p+"/", s+"/") {
			c.rep.add("filesystem", doctorWarn, fmt.Sprintf("%s (%s) looks like a synced folder (%s)", p, name, strings.TrimPrefix(s, "/")),
				"move the data directory to a local folder a sync client does not manage: SQLite WAL files must not be synced")
			return
		}
	}
	lname := strings.ToLower(name)
	switch {
	case networkFS[lname]:
		c.rep.add("filesystem", doctorFail, fmt.Sprintf("%s is on a network file system (%s): SQLite WAL is not supported there", p, name),
			"move the data directory to a local POSIX disk (ext4, xfs, btrfs, apfs, ...)")
	case syncedFS[lname] || strings.HasPrefix(lname, "fuse"):
		c.rep.add("filesystem", doctorWarn, fmt.Sprintf("%s is on %s (FUSE, a sync client or a VM shared folder): locking may not work", p, name),
			"prefer a local POSIX disk for the data directory")
	default:
		c.rep.add("filesystem", doctorOK, fmt.Sprintf("%s is on %s", p, name), "")
	}
}

// openDoctorDB opens mcp-gateway.db strictly read-only: mode=ro and query_only, and immutable when its -wal or -shm
// file is missing (a read-only WAL reader would otherwise create them, as the user running doctor).
func openDoctorDB(path string, walExists, shmExists bool) (*sql.DB, error) {
	q := url.Values{}
	for _, p := range []string{"busy_timeout(5000)", "query_only(1)", "mmap_size(0)"} {
		q.Add("_pragma", p)
	}
	q.Set("mode", "ro")
	if !walExists || !shmExists {
		q.Set("immutable", "1")
	}
	db, err := sql.Open("sqlite", "file:"+path+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

func (c *doctorRun) checkDatabase() {
	switch {
	case !c.dbExists:
		c.rep.add("sqlite", doctorWarn, "skipped: no mcp-gateway.db", "")
		return
	case c.hasEUID && c.euid == 0:
		c.rep.add("sqlite", doctorWarn, "skipped: not opened as root (it could leave root-owned -wal/-shm files)", "run doctor without sudo")
		return
	}
	path := filepath.Join(c.data, mcpgw.DBName)
	db, err := openDoctorDB(path, c.walExists, c.shmExists)
	if err != nil {
		c.rep.add("sqlite", doctorFail, "cannot open read-only: "+err.Error(), "")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var res string
	if err := db.QueryRowContext(ctx, `PRAGMA quick_check`).Scan(&res); err != nil {
		_ = db.Close()
		c.rep.add("sqlite", doctorFail, "PRAGMA quick_check: "+err.Error(),
			"check the owner and mode of mcp-gateway.db and its -wal/-shm files; stop other users' processes on it")
		return
	}
	if res != "ok" {
		_ = db.Close()
		c.rep.add("sqlite", doctorFail, "PRAGMA quick_check: "+clipText(res, 200),
			"stop the gateway and the extension, back up the data directory and restore mcp-gateway.db from a copy")
		return
	}
	c.rep.add("sqlite", doctorOK, "PRAGMA quick_check: ok", "")
	c.db = db
	var v int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&v); err != nil {
		c.rep.add("schema-version", doctorFail, "PRAGMA user_version: "+err.Error(), "")
	} else {
		known := mcpgw.SchemaVersion()
		switch {
		case v > known:
			c.rep.add("schema-version", doctorFail, fmt.Sprintf("schema version %d is newer than this program's %d", v, known),
				"upgrade personal-agent-club to the version that wrote the database")
		case v < known:
			c.rep.add("schema-version", doctorWarn, fmt.Sprintf("schema version %d, this program writes %d", v, known),
				"restart mcp-gateway with this version to bring the schema up to date (doctor never migrates)")
		default:
			c.rep.add("schema-version", doctorOK, fmt.Sprintf("schema version %d (current)", v), "")
		}
	}
	c.checkHeartbeat(ctx)
}

func (c *doctorRun) checkHeartbeat(ctx context.Context) {
	var m mcpgw.GatewayMeta
	var tok int
	err := c.db.QueryRowContext(ctx, `SELECT issuer, resource, version, has_github_ro_token, started_at, updated_at,
		stopped_at FROM mcp_gateway_meta WHERE id = 1`).Scan(&m.Issuer, &m.Resource, &m.Version, &tok, &m.StartedAt,
		&m.UpdatedAt, &m.StoppedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || strings.Contains(err.Error(), "no such table") {
			c.rep.add("heartbeat", doctorWarn, "no gateway heartbeat: mcp-gateway has never run with this database",
				"start personal-agent-club mcp-gateway -data "+shellQuote(c.data)+" -issuer https://...")
			return
		}
		c.rep.add("heartbeat", doctorFail, "reading mcp_gateway_meta: "+err.Error(), "")
		return
	}
	m.HasGitHubROToken = tok != 0
	c.meta, c.metaOK = m, true
	now := c.env.now()
	age := now.Sub(time.UnixMilli(m.UpdatedAt)).Round(time.Second)
	desc := fmt.Sprintf("issuer %s, version %s", m.Issuer, m.Version)
	switch {
	case m.StoppedAt != 0:
		c.rep.add("heartbeat", doctorWarn, fmt.Sprintf("gateway stopped cleanly at %s (%s)",
			time.UnixMilli(m.StoppedAt).Local().Format(time.DateTime), desc), "start mcp-gateway again if it should be running")
	case m.Live(now):
		c.rep.add("heartbeat", doctorOK, fmt.Sprintf("gateway running: last heartbeat %s ago (%s)", age, desc), "")
	case age < 0:
		c.rep.add("heartbeat", doctorWarn, fmt.Sprintf("heartbeat is %s in the future: the clock moved", -age),
			"check this computer's clock (NTP)")
	default:
		c.rep.add("heartbeat", doctorWarn, fmt.Sprintf("heartbeat is stale: last one %s ago (more than %s): the gateway is not running (crashed, stopped or asleep)",
			age, mcpgw.MetaStaleAfter), "check the gateway's service/log and restart mcp-gateway")
	}
}

func (c *doctorRun) checkSpace(space string) {
	switch {
	case !core.ValidSpace(space):
		c.rep.add("space", doctorFail, fmt.Sprintf("invalid space name %q", space), "")
	case !datadir.HasSpace(c.data, space):
		c.rep.add("space", doctorWarn, fmt.Sprintf("no space %q in the data directory: no account can pair", space),
			"check -data and -space (the Persona extension creates the space on first start)")
	default:
		c.rep.add("space", doctorOK, fmt.Sprintf("space %q exists", space), "")
	}
}

// checkIssuer validates -issuer (or the heartbeat's) and returns the canonical one to probe ("" if none).
func (c *doctorRun) checkIssuer(raw string) string {
	source := "-issuer"
	if strings.TrimSpace(raw) == "" {
		if !c.metaOK {
			c.rep.add("issuer", doctorOK, "not checked: no -issuer given and no gateway heartbeat to read one from", "")
			return ""
		}
		raw, source = c.meta.Issuer, "the gateway's heartbeat"
	}
	iss, err := mcpgw.CheckIssuer(raw)
	if err != nil {
		c.rep.add("issuer", doctorFail, fmt.Sprintf("%s %q: %v", source, raw, err),
			"use the public https origin with no path, e.g. -issuer https://mcp.example.com")
		return ""
	}
	if strings.HasPrefix(iss, "http://") {
		c.rep.add("issuer", doctorWarn, fmt.Sprintf("%s %s is plain http on loopback: cloud agents cannot reach it", source, iss),
			"put a TLS reverse proxy or a Tailscale Funnel in front and use its https origin")
		return iss
	}
	if c.metaOK && source == "-issuer" && c.meta.Issuer != "" && c.meta.Issuer != iss {
		c.rep.add("issuer", doctorWarn, fmt.Sprintf("-issuer %s differs from the running gateway's %s", iss, c.meta.Issuer),
			"restart mcp-gateway with the intended -issuer (clients paired at the old one keep their resource)")
		return iss
	}
	c.rep.add("issuer", doctorOK, fmt.Sprintf("%s %s is a valid https origin", source, iss), "")
	return iss
}

// probeIssuer GETs <issuer>/.well-known/oauth-protected-resource: no body, no credential, no redirect followed.
func (c *doctorRun) probeIssuer(ctx context.Context, iss string) {
	if iss == "" {
		c.rep.add("issuer-probe", doctorWarn, "nothing to probe: no valid issuer", "pass -issuer https://...")
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	u := iss + "/.well-known/oauth-protected-resource"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		c.rep.add("issuer-probe", doctorFail, err.Error(), "")
		return
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.env.client.Do(req)
	if err != nil {
		c.rep.add("issuer-probe", doctorFail, "GET "+u+": "+probeError(err),
			"check DNS, the TLS reverse proxy or Funnel in front of the gateway, and that mcp-gateway is running")
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	switch {
	case resp.StatusCode == http.StatusOK:
		var meta struct {
			Resource string `json:"resource"`
		}
		if json.Unmarshal(body, &meta) != nil || meta.Resource == "" {
			c.rep.add("issuer-probe", doctorWarn, "GET "+u+": 200 but not the gateway's metadata",
				"check that the proxy forwards the issuer to mcp-gateway's -listen address")
			return
		}
		if meta.Resource != iss+"/mcp" {
			c.rep.add("issuer-probe", doctorWarn, fmt.Sprintf("GET %s: resource is %s, want %s/mcp", u, meta.Resource, iss),
				"run mcp-gateway with -issuer "+iss)
			return
		}
		c.rep.add("issuer-probe", doctorOK, "GET "+u+": 200, the pairing window is open and the resource is "+meta.Resource, "")
		c.probeReadOnly(ctx, iss)
	case resp.StatusCode == http.StatusNotFound:
		c.rep.add("issuer-probe", doctorOK, "GET "+u+": 404 — the issuer is reachable; this is the expected, safe answer while the "+
			"pairing window is closed (the gateway hides from new clients)",
			"to see the metadata itself, open the pairing window on Ensemble's 反向 MCP 网关 page and probe again")
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		c.rep.add("issuer-probe", doctorWarn, fmt.Sprintf("GET %s: %d redirect to %s", u, resp.StatusCode, resp.Header.Get("Location")),
			"the proxy should forward the issuer origin as is: OAuth clients do not follow redirects of the metadata")
	default:
		c.rep.add("issuer-probe", doctorFail, fmt.Sprintf("GET %s: HTTP %d", u, resp.StatusCode),
			"check the reverse proxy and that mcp-gateway is running")
	}
}

// checkEndpoints reports the gateway's MCP endpoints and tool profiles (from this build's tool table: nothing is read
// or sent).
func (c *doctorRun) checkEndpoints(iss string) {
	info := mcpgw.Endpoints()
	saved := func(full, compact int) int {
		if full == 0 {
			return 0
		}
		return 100 - compact*100/full
	}
	base := "<issuer>"
	if iss != "" {
		base = iss
	}
	c.rep.add("endpoints", doctorOK, fmt.Sprintf("%s%s lists up to %d tools by tier; %s%s is forced read-only (%d read-only tools, "+
		"writes refused and audited as %s whatever the tier); ?profile=compact keeps every input schema and lists %d%% fewer bytes "+
		"(%d -> %d; read-only %d -> %d)", base, mcpgw.MCPPath, info.FullTools, base, mcpgw.MCPReadOnlyPath, info.ReadOnlyTools,
		mcpgw.CallReadOnlyEndpoint, saved(info.FullListBytes, info.CompactListBytes), info.FullListBytes, info.CompactListBytes,
		info.ReadOnlyListBytes, info.ROCompactBytes), "")
}

// probeReadOnly GETs the read-only endpoint's metadata once the root's answered (the window is open): no body, no
// credential, no redirect followed. 404 there means a gateway older than /mcp/ro.
func (c *doctorRun) probeReadOnly(ctx context.Context, iss string) {
	u := iss + "/.well-known/oauth-protected-resource" + mcpgw.MCPReadOnlyPath
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		c.rep.add("issuer-probe-ro", doctorFail, err.Error(), "")
		return
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.env.client.Do(req)
	if err != nil {
		c.rep.add("issuer-probe-ro", doctorWarn, "GET "+u+": "+probeError(err), "check the reverse proxy forwards every path to mcp-gateway")
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var meta struct {
		Resource string `json:"resource"`
	}
	switch {
	case resp.StatusCode == http.StatusOK && json.Unmarshal(body, &meta) == nil && meta.Resource == iss+mcpgw.MCPReadOnlyPath:
		c.rep.add("issuer-probe-ro", doctorOK, "GET "+u+": 200, the read-only endpoint is "+meta.Resource, "")
	case resp.StatusCode == http.StatusNotFound:
		c.rep.add("issuer-probe-ro", doctorWarn, "GET "+u+": 404: the running gateway predates the read-only endpoint "+mcpgw.MCPReadOnlyPath,
			"upgrade and restart mcp-gateway to offer "+iss+mcpgw.MCPReadOnlyPath)
	default:
		c.rep.add("issuer-probe-ro", doctorWarn, fmt.Sprintf("GET %s: HTTP %d, resource %q (want %s)", u, resp.StatusCode,
			meta.Resource, iss+mcpgw.MCPReadOnlyPath), "check that the proxy forwards the issuer to mcp-gateway's -listen address")
	}
}

// probeError shortens a client error (a timeout, a TLS failure, a refused connection).
func probeError(err error) string {
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return "timed out"
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		return clipText(ue.Err.Error(), 200)
	}
	return clipText(err.Error(), 200)
}

// checkFunnel looks at this computer's Tailscale read-only (mcpgw.CheckFunnel: status and serve status only) and at
// what the owner asked for in mcp_funnel.
func (c *doctorRun) checkFunnel(ctx context.Context, listen string) {
	if ctx == nil {
		ctx = context.Background()
	}
	var desired bool
	var state, furl, detail string
	if c.db != nil {
		var d int
		if err := c.db.QueryRowContext(ctx, `SELECT desired, state, url, detail FROM mcp_funnel WHERE id = 1`).Scan(&d, &state, &furl, &detail); err == nil {
			desired = d != 0
		}
	}
	target := ""
	if host, port, err := net.SplitHostPort(listen); err == nil && port != "" && port != "0" {
		ip := net.ParseIP(host)
		switch {
		case ip != nil && ip.IsLoopback() && ip.To4() == nil:
			target = "http://[::1]:" + port
		default:
			target = "http://127.0.0.1:" + port
		}
	}
	if c.env.tailscale == nil {
		c.rep.add("tailscale-funnel", doctorOK, "not checked", "")
		return
	}
	tctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	checks, _ := mcpgw.CheckFunnel(tctx, c.env.tailscale, target, c.env.now())
	asked := ""
	if desired {
		asked = "; the owner switched the Funnel on in Ensemble"
	}
	switch {
	case !checks.Installed:
		if desired {
			c.rep.add("tailscale-funnel", doctorWarn, "tailscale is not installed"+asked,
				"install Tailscale and sign in, or switch the Funnel off on the 反向 MCP 网关 page")
		} else {
			c.rep.add("tailscale-funnel", doctorOK, "tailscale is not installed (the Funnel is not used)", "")
		}
	case state == mcpgw.FunnelError:
		c.rep.add("tailscale-funnel", doctorWarn, "the gateway's last Funnel attempt failed: "+clipText(detail, 200),
			"fix what is missing ("+strings.Join(checks.Missing, ", ")+") in the Tailscale admin console, then switch it on again")
	case len(checks.Missing) > 0:
		st := doctorOK
		fix := ""
		if desired {
			st = doctorWarn
			fix = "fix it in the Tailscale admin console (tailscale up, HTTPS certificates, the funnel node attribute)"
		}
		c.rep.add("tailscale-funnel", st, "Funnel not usable: "+strings.Join(checks.Missing, ", ")+asked, fix)
	case state == mcpgw.FunnelOn && furl != "":
		c.rep.add("tailscale-funnel", doctorOK, fmt.Sprintf("Funnel on at %s (node %s)", furl, checks.DNSName), "")
	default:
		c.rep.add("tailscale-funnel", doctorOK, fmt.Sprintf("ready: node %s could publish %s on port %d%s",
			checks.DNSName, target, checks.Port, asked), "")
	}
}

// checkToken checks the read-only GitHub token file exactly as mcp-gateway does (mcpgw.LoadGitHubTokenFile): a
// regular file, not a link, mode 0600 or stricter, the data directory owner's, one github_pat_ token. The token is
// never kept or printed, and the errors name the file only.
func (c *doctorRun) checkToken(path string, dirOK bool) {
	if path == "" {
		c.rep.add("github-token", doctorOK, "no -github-ro-token-file: public allowlisted repositories only", "")
		return
	}
	if !dirOK {
		c.rep.add("github-token", doctorFail, "cannot be checked without the data directory", "")
		return
	}
	if err := c.env.checkToken(path, c.data); err != nil {
		c.rep.add("github-token", doctorFail, err.Error(),
			"make it a regular file (not a link) you own, chmod 600, holding one fine-grained read-only github_pat_ token")
		return
	}
	c.rep.add("github-token", doctorOK, path+": regular file, mode 0600 or stricter, owner ok, github_pat_ form ok", "")
}

func printDoctor(w io.Writer, r *doctorReport) {
	fmt.Fprintf(w, "personal-agent-club doctor %s\ndata: %s  space: %s\n\n", r.Version, r.Data, r.Space)
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	for _, c := range r.Checks {
		fmt.Fprintf(tw, "  %s\t%s\t%s\n", strings.ToUpper(string(c.Status)), c.ID, c.Summary)
		if c.Fix != "" {
			fmt.Fprintf(tw, "  \t\tfix: %s\n", c.Fix)
		}
	}
	_ = tw.Flush()
	fmt.Fprintf(w, "\nresult: %s (%d ok, %d warn, %d fail)\n", r.Status, r.Counts.OK, r.Counts.Warn, r.Counts.Fail)
}

func clipText(s string, n int) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "\n", " ")
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

// shellQuote quotes a path for a suggested command.
func shellQuote(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\n'\"\\$`!*?[]{}()<>|&;#~") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
