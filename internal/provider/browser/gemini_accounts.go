package browser

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/ensemble/internal/provider"
)

const (
	// geminiProbeSlot is the dedicated ego-lite task space used to discover signed-in Google accounts so active
	// account tabs are never navigated away or disturbed during pairing.
	geminiProbeSlot = "pac-gemini-probe"
	// geminiMaxProbeAccounts is the maximum number of Google /u/<n> slots inspected when discovering accounts or
	// healing index drift.
	geminiMaxProbeAccounts = 8
	// geminiLegacyOwnerKey remembers which Google email claimed the pre-multi-account unscoped localStorage keys.
	geminiLegacyOwnerKey = "ensemble.gemini.legacy_owner"
)

// DiscoveredAccount is one signed-in Google account found on gemini.google.com inside a browser.
type DiscoveredAccount struct {
	Email    string `json:"email"`
	Name     string `json:"name,omitempty"`
	AuthUser int    `json:"auth_user"`
}

// geminiAccountTarget holds the resolved routing and localStorage isolation parameters for one Gemini credential.
type geminiAccountTarget struct {
	cred        Credential
	email       string // normalized target Google email; "" for legacy single-account credentials
	pinnedEmail string // the Google email a legacy credential was paired as (Credential.PinnedEmail); "" when unknown
	authUser    int    // preferred /u/<n> index; -1 for legacy single-account credentials
	mainKey     string
	startedKey  string
	computerKey string
}

// hasExplicitAccount reports whether this credential targets a specific Google account (/u/<n> and/or email,
// including a legacy credential pinned to the email it was paired as) rather than an unpinned legacy single-account
// binding. Such targets are routed to their account's own /u/<n>, found by email, never to whatever /u/0 shows.
func (t geminiAccountTarget) hasExplicitAccount() bool {
	return t.email != "" || t.pinnedEmail != "" || t.authUser >= 0
}

// wantEmail is the Google account the scripts must find on the page: the explicit one, or the pinned one of a legacy
// credential.
func (t geminiAccountTarget) wantEmail() string { return cmp.Or(t.email, t.pinnedEmail) }

// effectivePrefix returns "/u/<n>" for multi-account targets (preferring a runtime-resolved index when given), or ""
// for legacy single-account targets.
func (t geminiAccountTarget) effectivePrefix(resolved *int) string {
	if resolved != nil && *resolved >= 0 && t.hasExplicitAccount() {
		return fmt.Sprintf("/u/%d", *resolved)
	}
	if t.authUser >= 0 {
		return fmt.Sprintf("/u/%d", t.authUser)
	}
	if t.email != "" {
		return "/u/0"
	}
	return ""
}

func geminiAppURL(prefix, convID string) string {
	base := geminiOrigin + prefix + "/app"
	convID = strings.TrimPrefix(strings.TrimSpace(convID), "c_")
	if convID != "" {
		return base + "/" + convID
	}
	return base
}

func geminiSparkURLFor(prefix string) string {
	return geminiOrigin + prefix + "/gemini-spark"
}

// geminiAccountKeySuffix returns a stable, non-PII suffix for scoping origin-wide localStorage keys per Google
// email (or per /u/<n> index for auth_user-only bindings with n > 0), or "" for legacy unscoped credentials.
func geminiAccountKeySuffix(email string, authUser int) string {
	email = normalizeEmail(email)
	if email != "" {
		sum := sha256.Sum256([]byte(email))
		return hex.EncodeToString(sum[:6])
	}
	if authUser > 0 {
		return fmt.Sprintf("u%d", authUser)
	}
	return ""
}

// geminiStorageKeys returns the per-account localStorage keys for main chat, started tasks, and remote computer.
// Legacy credentials (email == "" and authUser <= 0) continue using the unscoped keys directly.
func geminiStorageKeys(email string, authUser int) (mainKey, startedKey, computerKey string) {
	suf := geminiAccountKeySuffix(email, authUser)
	if suf == "" {
		return geminiMainKey, geminiStartedKey, geminiComputerKey
	}
	return geminiMainKey + "." + suf, geminiStartedKey + "." + suf, geminiComputerKey + "." + suf
}

func (a *Adapter) geminiTarget(rawCred string) geminiAccountTarget {
	cred, _ := ParseCredential(rawCred)
	email := normalizeEmail(cred.AccountEmail)
	authUser := -1
	if cached, ok := a.cachedAuthUser(cred); ok {
		authUser = cached
	} else if cred.AuthUser != nil && *cred.AuthUser >= 0 {
		authUser = *cred.AuthUser
	} else if email != "" {
		authUser = 0
	}
	pinned := ""
	if email == "" {
		pinned = normalizeEmail(cred.PinnedEmail)
	}
	mainKey, startedKey, compKey := geminiStorageKeys(email, authUser)
	if pinned != "" {
		// A pinned legacy credential keeps its unscoped slot and storage keys, but is routed like a scoped one: its
		// account is looked up by email across /u/<n>, starting at the index it was last found at (0 at first). Once
		// another Google account signs in first, the paired one is no longer /u/0, and reading /u/0 only would call
		// it signed out.
		mainKey, startedKey, compKey = geminiMainKey, geminiStartedKey, geminiComputerKey
		if authUser < 0 {
			authUser = 0
		}
	}
	return geminiAccountTarget{
		cred:        cred,
		email:       email,
		pinnedEmail: pinned,
		authUser:    authUser,
		mainKey:     mainKey,
		startedKey:  startedKey,
		computerKey: compKey,
	}
}

var _ provider.CredentialPinner = (*Adapter)(nil)

// PinCredential binds a legacy (unscoped) Gemini credential to the Google account it was paired as
// (externalAccountID "gemini:<email>"), so its scripts find that account's /u/<n> by e-mail and refuse a tab of
// another signed-in account. It keeps the credential's slot and storage keys; scoped, already pinned and non-Gemini
// credentials are left alone.
func (a *Adapter) PinCredential(credential, externalAccountID string) (string, bool) {
	if a.site.Provider != SiteGeminiTasks.Provider {
		return credential, false
	}
	cred, err := ParseCredential(credential)
	if err != nil || cred.AccountEmail != "" || cred.AuthUser != nil || cred.PinnedEmail != "" {
		return credential, false
	}
	email, ok := strings.CutPrefix(strings.TrimSpace(externalAccountID), "gemini:")
	email = normalizeEmail(email)
	if !ok || !strings.Contains(email, "@") {
		return credential, false
	}
	cred.PinnedEmail = email
	return EncodeCredential(cred), true
}

func geminiLegacyTarget() geminiAccountTarget {
	return geminiAccountTarget{
		authUser:    -1,
		mainKey:     geminiMainKey,
		startedKey:  geminiStartedKey,
		computerKey: geminiComputerKey,
	}
}

// geminiAccountAlias formats the display alias returned by Verify: the Google profile name on its own when present
// (so titles stay clean like "Gemini · Ada Lovelace"), falling back to the email address when no distinct name is
// available. The full Google email is always exposed via ExternalAccountID ("gemini:<email>") for subtitles and detail
// pages so mobile list titles never duplicate or truncate the email.
func geminiAccountAlias(name, email string) string {
	email = normalizeEmail(email)
	name = strings.TrimSpace(name)
	if name == "" || strings.EqualFold(name, email) {
		return email
	}
	switch strings.ToLower(name) {
	case "gemini", "google", "google gemini":
		if email != "" {
			return email
		}
	}
	return name
}

// geminiAccountInfoJS defines in-page helpers for reading the current Google /u/<n> prefix, numeric authuser index,
// and signed-in Google account email/name. SignOutOptions is queried before generic [aria-label*="@"] so a sidebar
// conversation title containing "@" never shadows the Google account button.
const geminiAccountInfoJS = `
const __uPrefix = () => {
  const m = String(location.pathname || "").match(/^(\/u\/\d+)(?:\/|$)/);
  return m ? m[1] : "";
};
const __currentAuthUser = () => {
  const m = String(location.pathname || "").match(/^\/u\/(\d+)(?:\/|$)/);
  return m ? parseInt(m[1], 10) : 0;
};
const __accountInfo = () => {
  const w = window.WIZ_global_data || {};
  const pickLabel = (sel) => [...document.querySelectorAll(sel)]
    .map(e => (typeof e.getAttribute === "function" ? e.getAttribute("aria-label") : "") || "")
    .find(l => l.includes("@")) || "";
  const label = pickLabel('a[href*="SignOutOptions"]') || pickLabel('header [aria-label*="@"], [data-ogsr-up] [aria-label*="@"]');
  // The label is localized: "Google Account: Ada Lovelace (ada@x.com)", "Google 账号：林某\n(ada@x.com)",
  // "Google 帳戶： 林某（ada@x.com）", or the name and the address on lines of their own. Only the address is
  // looked for by its shape; the name is what is left after the label's own prefix (up to the first colon).
  const bare = label.match(/([A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,})/);
  let name = "";
  if (bare) {
    const colon = label.search(/[:：]/);
    if (colon >= 0) {
      name = label.slice(colon + 1).replace(bare[1], " ").replace(/[()（）]/g, " ").replace(/\s+/g, " ").trim();
    }
  }
  const email = String(w.oPEP7c || (bare && bare[1]) || "").trim().toLowerCase();
  return { name, email, authUser: __currentAuthUser(), prefix: __uPrefix() };
};
`

// geminiStorageJS defines per-account localStorage helpers with safe one-time migration from the pre-multi-account
// unscoped keys (only for /u/0 or the recorded legacy owner, never leaking into secondary /u/1+ accounts). Legacy
// single-account runs also stamp legacy_owner from their own email when present so a secondary account that later
// drifts into /u/0 cannot claim them.
const geminiStorageJS = `
const __legacyOwnerKey = "` + geminiLegacyOwnerKey + `";
const __stampLegacyOwner = (curEmail) => {
  try {
    if (curEmail && !localStorage.getItem(__legacyOwnerKey)) {
      localStorage.setItem(__legacyOwnerKey, curEmail);
    }
  } catch (e) {}
};
const __canMigrateLegacy = (curEmail) => {
  try {
    const owner = String(localStorage.getItem(__legacyOwnerKey) || "").trim().toLowerCase();
    if (owner) return !!curEmail && owner === curEmail;
    return __currentAuthUser() === 0;
  } catch (e) { return false; }
};
const __readScoped = (scopedKey, legacyKey) => {
  try {
    const v = String(localStorage.getItem(scopedKey) || "");
    if (v) {
      if (legacyKey && legacyKey === scopedKey && __currentAuthUser() === 0) {
        __stampLegacyOwner(__accountInfo().email);
      }
      return v;
    }
    if (legacyKey && legacyKey !== scopedKey) {
      const info = __accountInfo();
      if (__canMigrateLegacy(info.email)) {
        const lv = String(localStorage.getItem(legacyKey) || "");
        if (lv) {
          localStorage.setItem(scopedKey, lv);
          __stampLegacyOwner(info.email);
          return lv;
        }
      }
    }
    return "";
  } catch (e) { return ""; }
};
const __writeScoped = (scopedKey, val) => {
  try { localStorage.setItem(scopedKey, String(val)); } catch (e) {}
};
`

// geminiEnsureAccountHelpersJS defines node-side Playwright helpers (__inspectGeminiPage, __waitGeminiReady,
// __ensureGeminiAccount) that route to the target Google account's /u/<n> URL, auto-heal /u/<n> index drift by
// matching email across /u/0..7, protect busy or mid-navigation tabs from concurrent reads or __pacReload, and fail
// closed with "account mismatch" rather than ever operating on the wrong Google account.
func geminiEnsureAccountHelpersJS() string {
	return fmt.Sprintf(`
const __inspectGeminiPage = (p) => p.evaluate((stop) => {
%s
%s
  if (__humanCheck()) return { humanCheck: true };
  const w = window.WIZ_global_data || {};
  const onHost = location.hostname === "gemini.google.com";
  const signedIn = onHost && !!w.SNlM0e;
  const info = signedIn ? __accountInfo() : { email: "", name: "", authUser: -1, prefix: "" };
  return {
    humanCheck: false,
    onHost,
    signedIn,
    busy: onHost && !!document.querySelector(stop),
    ready: String(document.readyState || ""),
    href: String(location.href || ""),
    path: String(location.pathname || ""),
    email: info.email,
    name: info.name,
    authUser: info.authUser,
    prefix: info.prefix,
  };
}, %q).catch(() => null);
const __waitGeminiReady = async (p, ms) => {
  await p.waitForFunction(() => {
    if (location.pathname.startsWith("/sorry")) return true;
    if (/accounts\.google\.com/i.test(location.hostname)) return true;
    const w = window.WIZ_global_data || {};
    if (w.SNlM0e && (w.oPEP7c || document.querySelector('a[href*="SignOutOptions"], [aria-label*="@"]'))) return true;
    return false;
  }, undefined, { timeout: ms }).catch(() => {});
};
const __ensureGeminiAccount = async (p, targetEmail, preferredIdx, pathSuffix, allowStay) => {
  const wantEmail = String(targetEmail || "").trim().toLowerCase();
  const hasIdx = typeof preferredIdx === "number" && preferredIdx >= 0;
  const suffix = pathSuffix || "/app";
  const matches = (st) => {
    if (!st || !st.signedIn) return false;
    if (wantEmail) return st.email === wantEmail;
    if (hasIdx) return st.authUser === preferredIdx;
    return true;
  };
  const forceReload = typeof __pacReload !== "undefined" && __pacReload;
  if (allowStay) {
    let cur = await __inspectGeminiPage(p);
    if (!cur || (cur.onHost && (!cur.signedIn || (wantEmail && !cur.email) || cur.ready === "loading"))) {
      await p.waitForLoadState("domcontentloaded").catch(() => {});
      await __waitGeminiReady(p, 5000);
      cur = await __inspectGeminiPage(p);
    }
    if (!cur) {
      const curURL = String(await Promise.resolve().then(() => p.url()).catch(() => ""));
      if (/^https:\/\/gemini\.google\.com\//.test(curURL)) return { error: "busy" };
    }
    // Never navigate away from an in-flight answer, even when __pacReload is set after an earlier failed read.
    // A stale /sorry page has signedIn=false and busy=false, so it falls through to p.goto(initialURL) and checks
    // humanCheck on the freshly loaded page (allowing recovery after the user solves the check).
    if (cur && cur.busy) {
      if (matches(cur)) {
        return { ok: true, authUser: cur.authUser, prefix: cur.prefix || (cur.authUser >= 0 ? "/u/" + cur.authUser : ""), email: cur.email, busy: true };
      }
      return { error: "busy" };
    }
    if (!forceReload && matches(cur)) {
      return { ok: true, authUser: cur.authUser, prefix: cur.prefix || (cur.authUser >= 0 ? "/u/" + cur.authUser : ""), email: cur.email, busy: false };
    }
  }
  const startIdx = hasIdx ? preferredIdx : 0;
  const urlFor = (idx, sfx) => "https://gemini.google.com/u/" + idx + sfx;
  const initialURL = (wantEmail || hasIdx) ? urlFor(startIdx, suffix) : ("https://gemini.google.com" + suffix);
  await p.goto(initialURL);
  await p.waitForLoadState("domcontentloaded").catch(() => {});
  await __waitGeminiReady(p, 5000);
  let cur = await __inspectGeminiPage(p);
  if (cur && cur.humanCheck) return { error: "human check" };
  if (!wantEmail) {
    if (!cur || !cur.signedIn) return { error: "auth" };
    if (hasIdx && cur.authUser !== startIdx) return { error: "account mismatch" };
    return { ok: true, authUser: cur.authUser, prefix: cur.prefix || (hasIdx ? "/u/" + startIdx : ""), email: cur.email, busy: cur.busy };
  }
  if (cur && cur.signedIn && cur.email === wantEmail) {
    return { ok: true, authUser: cur.authUser, prefix: cur.prefix || ("/u/" + (cur.authUser >= 0 ? cur.authUser : startIdx)), email: cur.email, busy: cur.busy };
  }
  // Index drift healing: locate targetEmail across /u/0..N without assuming its original index still holds.
  const seen = new Set();
  if (cur && cur.email) seen.add(cur.email);
  let misses = 0;
  for (let i = 0; i < %d; i++) {
    if (i === startIdx) continue;
    await p.goto(urlFor(i, "/app"));
    await p.waitForLoadState("domcontentloaded").catch(() => {});
    await __waitGeminiReady(p, 4000);
    const st = await __inspectGeminiPage(p);
    if (st && st.humanCheck) return { error: "human check" };
    if (!st || !st.signedIn || !st.email) {
      misses++;
      if (misses >= 2) break;
      continue;
    }
    if (st.email === wantEmail) {
      const idx = st.authUser >= 0 ? st.authUser : i;
      if (suffix !== "/app") {
        await p.goto(urlFor(idx, suffix));
        await p.waitForLoadState("domcontentloaded").catch(() => {});
        await __waitGeminiReady(p, 4000);
        const check = await __inspectGeminiPage(p);
        if (check && check.humanCheck) return { error: "human check" };
        if (!check || !check.signedIn || check.email !== wantEmail) return { error: "account mismatch" };
        return { ok: true, authUser: check.authUser >= 0 ? check.authUser : idx, prefix: check.prefix || ("/u/" + idx), email: check.email, busy: check.busy };
      }
      return { ok: true, authUser: idx, prefix: st.prefix || ("/u/" + idx), email: st.email, busy: st.busy };
    }
    // An index that bounced to an account already seen is an empty slot (signed out of, or past the last one):
    // it counts as a miss, so an account after a gap (/u/0 and /u/2 signed in, /u/1 not) is still found.
    if (seen.has(st.email) && st.authUser !== i) {
      misses++;
      if (misses >= 2) break;
      continue;
    }
    misses = 0;
    seen.add(st.email);
  }
  return { error: "account mismatch" };
};
`, geminiHumanCheckJS, geminiAccountInfoJS, geminiStopSel, geminiMaxProbeAccounts)
}

// geminiDiscoverScript probes /u/0/app .. /u/<max-1>/app in an isolated probe slot and returns every distinct
// signed-in Google account ({email, name, auth_user}). If /u/0 lands on gemini.google.com without SNlM0e (for
// example a Workspace account with Gemini disabled by admin), it still checks /u/1+; it breaks immediately at i === 0
// only when redirected to accounts.google.com (signed out completely).
func geminiDiscoverScript() string {
	return fmt.Sprintf(`
const __inspect = () => page.evaluate(() => {
%s
%s
  if (__humanCheck()) return { humanCheck: true };
  const w = window.WIZ_global_data || {};
  const signedOutRedirect = /accounts\.google\.com/i.test(String(location.hostname || ""));
  const onHost = location.hostname === "gemini.google.com";
  const signedIn = onHost && !!w.SNlM0e;
  const info = signedIn ? __accountInfo() : { email: "", name: "", authUser: -1 };
  return { humanCheck: false, signedOutRedirect, signedIn, email: info.email, name: info.name, authUser: info.authUser };
}).catch(() => null);
const __waitReady = async (ms) => {
  await page.waitForFunction(() => {
    if (location.pathname.startsWith("/sorry")) return true;
    if (/accounts\.google\.com/i.test(location.hostname)) return true;
    const w = window.WIZ_global_data || {};
    if (w.SNlM0e && (w.oPEP7c || document.querySelector('a[href*="SignOutOptions"], [aria-label*="@"]'))) return true;
    return false;
  }, undefined, { timeout: ms }).catch(() => {});
};
const accounts = [];
const seen = new Set();
let misses = 0;
try {
  for (let i = 0; i < %d; i++) {
    await page.goto("https://gemini.google.com/u/" + i + "/app");
    await page.waitForLoadState("domcontentloaded").catch(() => {});
    await __waitReady(5000);
    const st = await __inspect();
    if (st && st.humanCheck) return { error: "human check" };
    if (!st || !st.signedIn || !st.email) {
      if (i === 0 && (!st || st.signedOutRedirect)) break;
      misses++;
      if (misses >= 2) break;
      continue;
    }
    if (seen.has(st.email)) {
      // Bounced to an account already seen: an empty slot, as in __ensureGeminiAccount; an account after it is
      // still found.
      if (st.authUser !== i) {
        misses++;
        if (misses >= 2) break;
      }
      continue;
    }
    misses = 0;
    seen.add(st.email);
    accounts.push({ email: st.email, name: st.name || "", auth_user: st.authUser >= 0 ? st.authUser : i });
  }
} finally {
  if (typeof task !== "undefined" && task && typeof task.finish === "function") {
    const ack = await task.finish({ keep: [] });
    if (ack === false || ack?.tabClosed === false || ack?.ok === false) throw new Error("close unconfirmed");
  } else { throw new Error("close unsupported"); }
}
if (!accounts.length) return { error: "auth" };
return { accounts };
`, geminiHumanCheckJS, geminiAccountInfoJS, geminiMaxProbeAccounts)
}

// DiscoverGeminiAccounts inspects the signed-in Google accounts on gemini.google.com inside the browser on
// (machineID, backend), using an isolated probe slot so active account tabs are never disturbed.
func DiscoverGeminiAccounts(ctx context.Context, drv Driver, machineID, backend string) ([]DiscoveredAccount, error) {
	if drv == nil {
		return nil, &provider.Error{Code: provider.CodeUpstreamError}
	}
	machineID = strings.TrimSpace(machineID)
	backend = strings.TrimSpace(backend)
	if machineID == "" {
		return nil, &provider.Error{Code: provider.CodeAuthFailed}
	}
	timeout := 45 * time.Second
	if dl, ok := ctx.Deadline(); ok {
		if rem := time.Until(dl); rem > 0 && rem < timeout {
			timeout = max(rem, time.Second)
		}
	}
	runProbe := func(slot string) (RunResult, error) {
		return drv.Run(ctx, RunRequest{
			MachineID: machineID,
			Backend:   backend,
			Slot:      slot,
			Script:    geminiDiscoverScript(),
			TimeoutMS: int(timeout / time.Millisecond),
		})
	}
	res, err := runProbe(geminiProbeSlot)
	if err != nil && isBrowserNoResultError(err.Error()) && ctx.Err() == nil {
		res, err = runProbe(slotWithGen(geminiProbeSlot, 1))
	}
	if err != nil {
		return nil, classifyDriverError(ctx, err)
	}
	if strings.TrimSpace(res.Error) != "" {
		if isBrowserTimeoutOrBusy(res.Error) {
			return nil, &provider.Error{Code: provider.CodeBrowserBusy, Retryable: true}
		}
		return nil, &provider.Error{Code: provider.CodeUpstreamError, Retryable: true}
	}
	payload := scriptValue(res.Output)
	if payload == "" {
		return nil, &provider.Error{Code: provider.CodeUpstreamError, Retryable: true}
	}
	var out struct {
		Error    string              `json:"error"`
		Accounts []DiscoveredAccount `json:"accounts"`
	}
	if err := json.Unmarshal([]byte(payload), &out); err != nil {
		return nil, &provider.Error{Code: provider.CodeUpstreamError, Retryable: true}
	}
	if err := geminiError(out.Error); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var accounts []DiscoveredAccount
	for _, a := range out.Accounts {
		email := normalizeEmail(a.Email)
		if email == "" || seen[email] {
			continue
		}
		seen[email] = true
		idx := a.AuthUser
		if idx < 0 {
			idx = 0
		}
		accounts = append(accounts, DiscoveredAccount{
			Email:    email,
			Name:     strings.TrimSpace(a.Name),
			AuthUser: idx,
		})
	}
	if len(accounts) == 0 {
		return nil, &provider.Error{Code: provider.CodeAuthFailed}
	}
	return accounts, nil
}
