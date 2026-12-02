package extension

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/drive"
	"github.com/nwverse/ensemble/internal/protocol"
)

// The Drive bridge's tools (internal/drive). club_drive_list reads; club_drive_bind, club_drive_sync_in and
// club_drive_pull_out write and are all in the manifest's confirm_always, so the owner confirms each on the phone
// with a card that shows the dry run (files, bytes, what was left out and why). They are never run unattended and
// never bypassed by follow or auto. club_agent_start / club_agent_send take drive_refs to hand snapshots to an agent
// whose Google account is the binding's.
const (
	toolDriveList = "club_drive_list"
	toolDriveBind = "club_drive_bind"
	toolDriveIn   = "club_drive_sync_in"
	toolDriveOut  = "club_drive_pull_out"
)

// EnvRclone names the rclone program the bridge runs ("rclone" on PATH when unset).
const EnvRclone = "PERSONAL_AGENT_CLUB_RCLONE"

var driveReadTool = wire.ConnectorTool{Name: toolDriveList,
	Description: "Drive 文件桥（只读）：不带 binding_id 时列出已绑定的 Google Drive 目录（绑定邮箱、根目录、最近的快照及其输入/输出路径）；带 binding_id 时列出该绑定下 path（默认 ensemble-bridge）一层的文件。不含任何凭据。要把本地项目交给 Gemini 任务或取回它的产物时先调它。",
	InputSchema: schema(`{"type":"object","properties":{"binding_id":{"type":"string"},"path":{"type":"string","description":"相对绑定根目录的路径，如 ensemble-bridge/out/<snapshot>"}}}`)}

var driveWriteTools = []wire.ConnectorTool{
	{Name: toolDriveBind,
		Description: "把一个已用用户自己的 OAuth Client 配好的 rclone Google Drive remote 绑定为文件桥目录：只从本机的 rclone 配置文件读取（凭据不经过对话），校验 Drive 实际登录的邮箱并加密存入保险库。拒绝 rclone 公共 client_id。每次都要用户在手机上确认。",
		InputSchema: schema(`{"type":"object","properties":{"rclone_config_path":{"type":"string","description":"rclone.conf 的绝对路径"},"remote":{"type":"string","description":"remote 名，如 gdrive"},"root_folder_id":{"type":"string","description":"专属目录的 folder id；省略时用 remote 自己的 root_folder_id"},"email":{"type":"string","description":"预期的 Google 账号邮箱；和 Drive 实际账号不一致时拒绝"},"name":{"type":"string"}},"required":["rclone_config_path","remote"]}`)},
	{Name: toolDriveIn,
		Description: "把本地项目目录打包成一个不可变快照（bundle-<snap>.tar.gz + MANIFEST.md）单向上传到绑定的 Drive 目录 ensemble-bridge/in/<snap>/。上传前强制排除不可覆盖黑名单（.git、.env*、*.key、*.pem、credentials*、node_modules、vendor 等）、.gitignore 和所有符号链接，并对内容做密钥预检：发现私钥或 API Key 直接拒绝。account_id 是要用这份快照的账号（如 Gemini），它的邮箱必须和绑定的 Drive 邮箱一致。返回 snapshot，之后在 club_agent_start / club_agent_send 里用 drive_refs 引用。每次都要用户在手机上确认（卡片上有文件数、总大小和排除统计）。",
		InputSchema: schema(`{"type":"object","properties":{"binding_id":{"type":"string"},"source_dir":{"type":"string","description":"本地项目目录的绝对路径"},"account_id":{"type":"string","description":"要读这份快照的账号（邮箱须与绑定一致）"}},"required":["binding_id","source_dir","account_id"]}`)},
	{Name: toolDriveOut,
		Description: "把快照的输出目录 ensemble-bridge/out/<snap>/ 里的产物拉回本机一个新的隔离目录（绝不写进 Git 工作树、绝不覆盖已有文件）：删除符号链接、去掉可执行位，.tar.gz/.zip 按防 Zip Slip 规则解到旁边的 .extracted 目录。返回落盘路径。每次都要用户在手机上确认（卡片上有文件数和总大小）。",
		InputSchema: schema(`{"type":"object","properties":{"binding_id":{"type":"string"},"snapshot":{"type":"string"}},"required":["binding_id","snapshot"]}`)},
}

// driveRefsSchema is the drive_refs property club_agent_start and club_agent_send take.
const driveRefsSchema = `"drive_refs":{"type":"array","description":"可选（最多 5 个）：引用 club_drive_sync_in 生成的快照；会在消息末尾附上输入包、MANIFEST 和输出目录约定。绑定邮箱必须与这个账号的邮箱一致","items":{"type":"object","properties":{"binding_id":{"type":"string"},"snapshot":{"type":"string"}},"required":["binding_id","snapshot"]}}`

func init() {
	readTools.Tools = append(readTools.Tools, driveReadTool)
	writeTools.Tools = append(writeTools.Tools, driveWriteTools...)
	for i, w := range writeTools.Tools {
		if w.Name == toolStart || w.Name == toolSend {
			s := string(w.InputSchema)
			if at := strings.Index(s, `"properties":{`); at >= 0 {
				at += len(`"properties":{`)
				writeTools.Tools[i].InputSchema = schema(s[:at] + driveRefsSchema + "," + s[at:])
			}
		}
	}
}

// driveBridges is the bridge of each club the tools serve.
var driveBridges = struct {
	sync.Mutex
	m map[*core.Space]*drive.Bridge
}{m: map[*core.Space]*drive.Bridge{}}

// newDriveRunner is how the bridge reaches rclone (tests replace it).
var newDriveRunner = func() drive.Runner { return drive.CLI{Bin: os.Getenv(EnvRclone)} }

// driveOutRoot is where pulled files land: under the extension's data directory, or the temporary directory.
var driveOutRoot = func() string {
	if d := ext.Env().Data; d != "" {
		return filepath.Join(d, "drive-out")
	}
	return filepath.Join(os.TempDir(), "ensemble-drive-out")
}

func (t *tools) driveBridge(ctx context.Context) (*core.Space, *drive.Bridge, error) {
	space, err := t.club.Space(ctx, core.DefaultSpace)
	if err != nil {
		return nil, nil, err
	}
	driveBridges.Lock()
	defer driveBridges.Unlock()
	b, ok := driveBridges.m[space]
	if !ok {
		b = drive.New(space.DriveSettings(), space.DriveVault(), newDriveRunner(), driveOutRoot())
		b.Now = t.club.Now
		driveBridges.m[space] = b
	}
	return space, b, nil
}

// driveErr is a bridge error in the protocol's kinds.
func driveErr(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	switch {
	case errors.Is(err, drive.ErrInvalid):
		return protocol.Invalid(msg)
	case errors.Is(err, drive.ErrNotFound):
		return protocol.NotFound(msg)
	case errors.Is(err, drive.ErrEmailMismatch):
		return protocol.Failure("drive_email_mismatch", "Drive 绑定的 Google 账号和目标账号不是同一个，已拒绝："+msg)
	case errors.Is(err, drive.ErrBlocked):
		return protocol.Failure("drive_blocked", "安全策略拒绝："+msg)
	case errors.Is(err, drive.ErrUnsafePath):
		return protocol.Failure("drive_unsafe_path", "路径不安全，已拒绝："+msg)
	case errors.Is(err, drive.ErrNoRclone):
		return protocol.Unsupported(msg)
	}
	return err
}

type driveArgs struct {
	BindingID        string `json:"binding_id"`
	Path             string `json:"path"`
	SourceDir        string `json:"source_dir"`
	AccountID        string `json:"account_id"`
	Snapshot         string `json:"snapshot"`
	RcloneConfigPath string `json:"rclone_config_path"`
	Remote           string `json:"remote"`
	RootFolderID     string `json:"root_folder_id"`
	Email            string `json:"email"`
	Name             string `json:"name"`
}

func (t *tools) driveList(ctx context.Context, raw json.RawMessage) (wire.ConnectorCallResult, error) {
	var a driveArgs
	if err := args(raw, &a); err != nil {
		return wire.ConnectorCallResult{}, err
	}
	_, b, err := t.driveBridge(ctx)
	if err != nil {
		return wire.ConnectorCallResult{}, err
	}
	if a.BindingID != "" {
		bd, ents, err := b.List(ctx, a.BindingID, a.Path)
		if err != nil {
			return wire.ConnectorCallResult{}, driveErr(err)
		}
		out, _ := json.Marshal(map[string]any{"binding": bd, "path": a.Path, "entries": ents})
		return wire.ConnectorCallResult{Text: string(out)}, nil
	}
	bds, err := b.Bindings(ctx)
	if err != nil {
		return wire.ConnectorCallResult{}, err
	}
	type listed struct {
		drive.Binding
		FolderURL string `json:"folder_url"`
	}
	out := []listed{}
	for _, bd := range bds {
		out = append(out, listed{bd, bd.FolderURL()})
	}
	j, _ := json.Marshal(map[string]any{"bindings": out})
	text := string(j)
	if len(out) == 0 {
		text = "还没有绑定 Drive 目录：请用户先用自己的 OAuth Client 跑 rclone config 配一个 Google Drive remote（不要用 rclone 公共 client_id），再用 club_drive_bind 绑定。" + text
	}
	return wire.ConnectorCallResult{Text: text}, nil
}

// driveDeniedUnattended refuses a confirm_always Drive write from a background run: nobody is there to confirm.
func driveDeniedUnattended(space *core.Space, accountID, tool string) error {
	space.RecordAudit(core.AuditEntry{AccountID: accountID, Tool: tool, Operation: core.OpSend, Unattended: true,
		Verdict: core.Deny, Guard: "drive_confirm_always_unattended", Reason: "unattended_cannot_confirm_on_phone"})
	return protocol.Invalid("后台无人值守任务不能调用需要手机确认的 " + tool)
}

// driveTarget is the account a sync-in is for: one the assistant may write to, with its e-mail address.
func (t *tools) driveTarget(ctx context.Context, accountID string, unattended bool, tool string) (*core.Space, protocol.Account, core.Control, error) {
	if strings.TrimSpace(accountID) == "" {
		return nil, protocol.Account{}, "", protocol.Invalid("account_id is required")
	}
	return t.accountWithSpace(ctx, accountID, core.OpSend, unattended, tool)
}

func (t *tools) driveDescribe(ctx context.Context, p wire.ConnectorCallParams) (wire.ConnectorDescribeResult, error) {
	unattended := isUnattended(p.Track, p.TrackKind)
	var a driveArgs
	if err := args(p.Args, &a); err != nil {
		return wire.ConnectorDescribeResult{}, err
	}
	space, b, err := t.driveBridge(ctx)
	if err != nil {
		return wire.ConnectorDescribeResult{}, err
	}
	if unattended {
		return wire.ConnectorDescribeResult{}, driveDeniedUnattended(space, a.AccountID, p.Name)
	}
	audit := func(accountID string, level core.Control, reason string) {
		space.RecordAudit(core.AuditEntry{AccountID: accountID, Tool: p.Name, Operation: core.OpSend, Level: level,
			Verdict: core.Confirm, Bypass: false, Guard: "drive_confirm_always", Reason: reason})
	}
	switch p.Name {
	case toolDriveBind:
		in, err := driveBindInput(a)
		if err != nil {
			return wire.ConnectorDescribeResult{}, driveErr(err)
		}
		audit("", "", "drive_bind_requires_phone_confirm")
		var s strings.Builder
		fmt.Fprintf(&s, "rclone 配置：%s 里的 [%s]\n", a.RcloneConfigPath, a.Remote)
		fmt.Fprintf(&s, "Drive 目录：https://drive.google.com/drive/folders/%s（scope：%s）\n", in.RootFolderID, in.Scope)
		if in.Email != "" {
			fmt.Fprintf(&s, "预期账号：%s（和 Drive 实际账号不一致会拒绝）\n", in.Email)
		}
		s.WriteString("影响：OAuth Client 和 token 加密存进本扩展的保险库，之后只在每次运行 rclone 时写进一个用完即删的 0600 临时配置。")
		return wire.ConnectorDescribeResult{Action: wire.ConnectorAction{Name: "绑定 Google Drive 目录作为文件桥", Visible: "Google Drive"},
			Summary: s.String()}, nil
	case toolDriveIn:
		_, acct, level, err := t.driveTarget(ctx, a.AccountID, unattended, p.Name)
		if err != nil {
			return wire.ConnectorDescribeResult{}, err
		}
		bd, plan, err := b.PlanIn(ctx, a.BindingID, a.SourceDir, acct.Email)
		if err != nil {
			return wire.ConnectorDescribeResult{}, driveErr(err)
		}
		if err := plan.Blocked(); err != nil {
			space.RecordAudit(core.AuditEntry{AccountID: acct.AccountID, Tool: p.Name, Operation: core.OpSend, Level: level,
				Verdict: core.Deny, Guard: "drive_policy", Reason: "drive_sync_blocked"})
			return wire.ConnectorDescribeResult{}, driveErr(err)
		}
		audit(acct.AccountID, level, "drive_sync_in_requires_phone_confirm")
		return wire.ConnectorDescribeResult{
			Action:  wire.ConnectorAction{Name: "把「" + plan.Source + "」打包上传到 Google Drive（" + bd.Email + "），给 " + accountNameWithEmail(acct) + " 用", Visible: "Google Drive"},
			Summary: syncInSummary(bd, plan),
		}, nil
	case toolDriveOut:
		bd, snap, pp, err := b.PlanOut(ctx, a.BindingID, a.Snapshot)
		if err != nil {
			return wire.ConnectorDescribeResult{}, driveErr(err)
		}
		if err := pp.Blocked(); err != nil {
			return wire.ConnectorDescribeResult{}, driveErr(err)
		}
		if err := drive.CheckOutRoot(b.OutRoot); err != nil {
			return wire.ConnectorDescribeResult{}, driveErr(err)
		}
		audit("", "", "drive_pull_out_requires_phone_confirm")
		var s strings.Builder
		fmt.Fprintf(&s, "来源：Google Drive（%s）%s/\n", bd.Email, snap.OutPath())
		fmt.Fprintf(&s, "dry-run：%d 个文件，共 %s\n", pp.Files, humanBytes(pp.Bytes))
		if len(pp.Excluded) > 0 {
			fmt.Fprintf(&s, "不拉回：%s\n", countsWords(pp.Excluded))
		}
		if len(pp.Samples) > 0 {
			fmt.Fprintf(&s, "例如：%s\n", strings.Join(pp.Samples, "、"))
		}
		fmt.Fprintf(&s, "落到：%s/%s/%s/<时间>/（新建的隔离目录，不碰任何 Git 工作树）\n", b.OutRoot, bd.ID, snap.ID)
		s.WriteString("处理：删除符号链接，去掉可执行位，压缩包按防 Zip Slip 规则解到 .extracted 目录。")
		return wire.ConnectorDescribeResult{Action: wire.ConnectorAction{Name: "从 Google Drive 拉回快照 " + snap.ID + " 的产物", Visible: "Google Drive"},
			Summary: s.String()}, nil
	}
	return wire.ConnectorDescribeResult{}, ext.UnknownMethod(p.Name)
}

func syncInSummary(bd drive.Binding, p drive.Plan) string {
	var s strings.Builder
	fmt.Fprintf(&s, "来源：%s\n", p.Root)
	fmt.Fprintf(&s, "目标：Google Drive（%s）%s 下的 %s/<快照>/\n", bd.Email, bd.FolderURL(), drive.InDir)
	fmt.Fprintf(&s, "dry-run：%d 个文件，共 %s，打包为 bundle-<快照>.tar.gz + MANIFEST.md\n", p.FileCount, humanBytes(p.TotalBytes))
	if len(p.Excluded) > 0 {
		fmt.Fprintf(&s, "已排除：%s\n", countsWords(p.Excluded))
		reasons := make([]string, 0, len(p.Samples))
		for r := range p.Samples {
			reasons = append(reasons, r)
		}
		sort.Strings(reasons)
		for _, r := range reasons {
			fmt.Fprintf(&s, "· %s：%s\n", r, strings.Join(p.Samples[r], "、"))
		}
	}
	s.WriteString("密钥预检：通过。单向上传，不改本地文件，不覆盖 Drive 上已有文件。")
	return s.String()
}

func countsWords(m map[string]int) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s %d", k, m[k]))
	}
	return strings.Join(parts, "，")
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

// driveBindInput reads the binding from the rclone config file named: the OAuth material never passes through the
// conversation.
func driveBindInput(a driveArgs) (drive.BindInput, error) {
	if !filepath.IsAbs(a.RcloneConfigPath) || strings.TrimSpace(a.Remote) == "" {
		return drive.BindInput{}, fmt.Errorf("%w: rclone_config_path (absolute) and remote are required", drive.ErrInvalid)
	}
	fi, err := os.Stat(a.RcloneConfigPath)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > 1<<20 {
		return drive.BindInput{}, fmt.Errorf("%w: cannot read the rclone config %s", drive.ErrInvalid, a.RcloneConfigPath)
	}
	text, err := os.ReadFile(a.RcloneConfigPath)
	if err != nil {
		return drive.BindInput{}, fmt.Errorf("%w: cannot read the rclone config %s", drive.ErrInvalid, a.RcloneConfigPath)
	}
	if strings.Contains(string(text), "RCLONE_ENCRYPT_V0") {
		return drive.BindInput{}, fmt.Errorf("%w: the rclone config is password-encrypted; export an unencrypted copy of this remote", drive.ErrInvalid)
	}
	return drive.BindFromRcloneConfig(string(text), strings.TrimSpace(a.Remote), strings.TrimSpace(a.RootFolderID), strings.TrimSpace(a.Email), a.Name)
}

func (t *tools) driveDo(ctx context.Context, p wire.ConnectorDoParams) (wire.ConnectorCallResult, error) {
	// The checks again: the account's level, the e-mail addresses and the files may have changed since the card.
	unattended := isUnattended(p.Track, p.TrackKind)
	var a driveArgs
	if err := args(p.Args, &a); err != nil {
		return wire.ConnectorCallResult{}, err
	}
	space, b, err := t.driveBridge(ctx)
	if err != nil {
		return wire.ConnectorCallResult{}, err
	}
	if unattended {
		return wire.ConnectorCallResult{}, driveDeniedUnattended(space, a.AccountID, p.Name)
	}
	audit := func(accountID string, level core.Control, reason string) {
		space.RecordAudit(core.AuditEntry{AccountID: accountID, Tool: p.Name, Operation: core.OpSend, Level: level,
			Verdict: core.Confirm, Bypass: false, Guard: "drive_confirm_always", Reason: reason})
	}
	switch p.Name {
	case toolDriveBind:
		in, err := driveBindInput(a)
		if err != nil {
			return wire.ConnectorCallResult{}, driveErr(err)
		}
		audit("", "", "drive_bind_confirmed_by_owner")
		bd, err := b.Bind(ctx, in)
		if err != nil {
			return wire.ConnectorCallResult{}, driveErr(err)
		}
		j, _ := json.Marshal(bd)
		return wire.ConnectorCallResult{Text: "已绑定（Drive 账号 " + bd.Email + "）：" + string(j)}, nil
	case toolDriveIn:
		_, acct, level, err := t.driveTarget(ctx, a.AccountID, unattended, p.Name)
		if err != nil {
			return wire.ConnectorCallResult{}, err
		}
		audit(acct.AccountID, level, "drive_sync_in_confirmed_by_owner")
		snap, _, err := b.SyncIn(ctx, a.BindingID, a.SourceDir, acct.Email)
		if err != nil {
			return wire.ConnectorCallResult{}, driveErr(err)
		}
		j, _ := json.Marshal(map[string]any{"snapshot": snap, "input": snap.InPath() + "/" + drive.BundleName(snap.ID),
			"manifest": snap.InPath() + "/" + drive.ManifestName, "output": snap.OutPath() + "/",
			"drive_refs": []drive.Ref{{BindingID: snap.BindingID, Snapshot: snap.ID}}})
		return wire.ConnectorCallResult{Text: fmt.Sprintf("已上传快照 %s（%d 个文件，%s）。派活时在 club_agent_start / club_agent_send 里带上 drive_refs。\n%s",
			snap.ID, snap.Files, humanBytes(snap.Bytes), j)}, nil
	case toolDriveOut:
		audit("", "", "drive_pull_out_confirmed_by_owner")
		res, err := b.PullOut(ctx, a.BindingID, a.Snapshot)
		if err != nil {
			return wire.ConnectorCallResult{}, driveErr(err)
		}
		j, _ := json.Marshal(res)
		return wire.ConnectorCallResult{Text: "已拉回到隔离目录 " + res.Dir + "（不是 Git 工作树；请用户检查后再自行合入）：" + string(j)}, nil
	}
	return wire.ConnectorCallResult{}, ext.UnknownMethod(p.Name)
}

// withDriveRefs is text with the drive_refs block appended, every ref checked against the target account's e-mail.
func (t *tools) withDriveRefs(ctx context.Context, space *core.Space, accountID, text string, refs []drive.Ref) (string, error) {
	if len(refs) == 0 {
		return text, nil
	}
	acct, err := space.Account(ctx, accountID)
	if err != nil {
		return "", err
	}
	_, b, err := t.driveBridge(ctx)
	if err != nil {
		return "", err
	}
	block, err := b.RefsText(ctx, refs, acct.Email)
	if err != nil {
		space.RecordAudit(core.AuditEntry{AccountID: accountID, Tool: "drive_refs", Operation: core.OpSend,
			Verdict: core.Deny, Guard: "drive_refs", Reason: protocol.ReasonOf(driveErr(err))})
		return "", driveErr(err)
	}
	return text + block, nil
}
