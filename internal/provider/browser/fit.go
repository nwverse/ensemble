package browser

import "unicode/utf16"

// len16 is s's length in UTF-16 code units, the unit fitJS counts offsets and full_chars in.
func len16(s string) int { return len(utf16.Encode([]rune(s))) }

// fitTailUnits is how many UTF-16 code units of the text a caller has __fitPart checks before the offset it resumes at.
const fitTailUnits = 64

// tail16 is the end of s, at most fitTailUnits UTF-16 code units, never starting inside a surrogate pair.
func tail16(s string) string {
	u := utf16.Encode([]rune(s))
	if len(u) <= fitTailUnits {
		return s
	}
	u = u[len(u)-fitTailUnits:]
	if utf16.IsSurrogate(rune(u[0])) && u[0] >= 0xDC00 {
		u = u[1:]
	}
	return string(utf16.Decode(u))
}

// fitJS defines in-page helpers that keep messages within a byte budget (browser.run answers at most 60000 bytes)
// without losing track of what did not fit:
//   - __fitText(m, budget) is m with its text cut to the longest beginning whose JSON fits in budget bytes, marked
//     truncated with full_chars (the whole text's length in UTF-16 code units); a surrogate pair is never split.
//   - __fitBudget(all, budget) keeps the newest messages of all (oldest first) within budget as {messages, omitted}:
//     the newest message alone over budget is cut by __fitText, and every older message that does not fit is
//     listed in omitted as {id, chars, at, owner} instead of being left out silently (a blank one has nothing to read
//     and is left out).
//   - __fitPart(m, offset, budget, tail) is one continuation part of m's text from offset, {id, offset, text,
//     total_chars, done}, within budget bytes; neither end splits a surrogate pair. tail is the end of the text the
//     caller has before offset: when m's text does not have it right before offset (or is shorter than offset), the
//     message changed since and the part is {mismatch: true}, so a stale beginning is never stitched to a new end.
const fitJS = `
const __fitHigh = c => c >= 0xD800 && c <= 0xDBFF;
const __fitLongest = (n, fits) => {
  let lo = 0, hi = n;
  while (lo < hi) {
    const mid = Math.ceil((lo + hi) / 2);
    if (fits(mid)) lo = mid; else hi = mid - 1;
  }
  return lo;
};
const __fitText = (m, budget) => {
  const enc = new TextEncoder();
  const text = String(m.text || "");
  const cut = k => ({ ...m, text: text.slice(0, k), truncated: true, full_chars: text.length });
  let k = __fitLongest(text.length, k => enc.encode(JSON.stringify(cut(k))).length <= budget);
  if (k > 0 && __fitHigh(text.charCodeAt(k - 1))) k--;
  return cut(k);
};
const __fitBudget = (all, budget) => {
  const enc = new TextEncoder();
  const messages = [];
  const omitted = [];
  for (let i = all.length - 1; i >= 0; i--) {
    const n = enc.encode(JSON.stringify(all[i])).length;
    if (n > budget) {
      if (messages.length === 0) messages.unshift(__fitText(all[i--], budget));
      for (; i >= 0; i--) if (String(all[i].text || "").trim()) omitted.push({ id: all[i].id, chars: String(all[i].text || "").length, at: all[i].at, owner: all[i].owner });
      break;
    }
    budget -= n;
    messages.unshift(all[i]);
  }
  return { messages, omitted };
};
const __fitPart = (m, offset, budget, tail) => {
  const enc = new TextEncoder();
  const text = String(m.text || "");
  const at = Math.floor(offset) || 0;
  tail = String(tail || "");
  if (at > text.length || (tail && text.slice(Math.max(0, at - tail.length), at) !== tail)) return { id: m.id, mismatch: true };
  let start = Math.max(0, Math.min(Math.floor(offset) || 0, text.length));
  if (start > 0 && start < text.length && __fitHigh(text.charCodeAt(start - 1))) start--;
  const part = k => ({ id: m.id, offset: start, text: text.slice(start, start + k), total_chars: text.length, done: start + k >= text.length });
  let k = __fitLongest(text.length - start, k => enc.encode(JSON.stringify(part(k))).length <= budget);
  if (k > 0 && start + k < text.length && __fitHigh(text.charCodeAt(start + k - 1))) k--;
  return part(k);
};
`
