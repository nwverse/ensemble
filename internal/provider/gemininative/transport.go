package gemininative

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Origin is the Gemini App's native front end.
const Origin = "https://robinfrontend-pa.googleapis.com"

const userAgent = "ensemble-gemini-native/1.0"

// Response bounds (gemini-app2api's NATIVE_RESPONSE_LIMITS): every frame repeats the whole text so far.
const (
	maxFrames     = 4096
	maxFrameBytes = 1 << 20
	maxWireBytes  = 256 << 20
)

// failure classes of a turn.
const (
	failQuota       = "quota"       // the account's allowance for the model is out: rest it, try another
	failQuotaLow    = "quota_low"   // a transient budget-low downgrade
	failAuth        = "auth"        // the token was refused: refresh once, then rest the account
	failUnavailable = "unavailable" // Google's front end is down (503): not the account's fault
	failDowngrade   = "downgrade"   // the answer came from another model than asked: never shown
	failRefused     = "refused"     // Gemini declined to answer
	failTransport   = "transport"   // the connection broke after the request went out: unconfirmed
	failProtocol    = "protocol"    // an answer we cannot read
	failHTTP2       = "http2"       // the client in use cannot speak HTTP/2
)

// turnError is why a turn did not answer. Accepted says Google may have taken the turn (the request was written and
// no refusal came before any answer): such a turn is never tried on another account.
type turnError struct {
	Class      string
	HTTPStatus int
	GRPCStatus int
	RetryAfter time.Duration
	Accepted   bool
	Cause      string
}

func (e *turnError) Error() string { return "gemininative: turn failed: " + e.Class }

// turnResult is a turn's answer.
type turnResult struct {
	Text           string
	Completed      bool
	Attribution    string
	ConversationID string
	Images         []generatedImage
}

// grace is how long a turn that said it is complete may keep its stream open before it is taken as ended.
const completeGrace = 2 * time.Second

// runTurn sends one ProcessQuery turn with token and reads its answer. Nothing of the token, the prompt or the
// answer is logged.
func (a *Adapter) runTurn(ctx context.Context, token string, r turnRequest, strict bool) (turnResult, error) {
	body, err := buildTurn(r)
	if err != nil {
		return turnResult{}, &turnError{Class: failProtocol, Cause: "request"}
	}
	ctx, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.origin+RPCPath, bytes.NewReader(body))
	if err != nil {
		return turnResult{}, &turnError{Class: failProtocol, Cause: "request"}
	}
	req.ContentLength = int64(len(body))
	req.Header.Set("authorization", "Bearer "+token)
	req.Header.Set("content-type", "application/grpc")
	req.Header.Set("grpc-timeout", strconv.FormatInt(a.timeout.Milliseconds(), 10)+"m")
	req.Header.Set("te", "trailers")
	req.Header.Set("user-agent", userAgent)
	resp, err := a.client.Do(req)
	if err != nil {
		// No answer came: it may or may not have reached Google.
		return turnResult{}, &turnError{Class: failTransport, Accepted: true, Cause: "no response"}
	}
	defer resp.Body.Close()
	if resp.ProtoMajor != 2 {
		return turnResult{}, &turnError{Class: failHTTP2, HTTPStatus: resp.StatusCode, Cause: "HTTP/" + strconv.Itoa(resp.ProtoMajor)}
	}
	if e := classifyStatus(resp.StatusCode, resp.Header, a.now()); e != nil {
		return turnResult{}, e
	}
	frames := make(chan []byte)
	done := make(chan error, 1)
	go func() {
		defer close(frames)
		total, count := 0, 0
		for {
			f, err := readFrame(resp.Body, maxFrameBytes)
			if err != nil {
				if errors.Is(err, io.EOF) {
					err = nil
				}
				done <- err
				return
			}
			count++
			total += len(f) + 5
			if count > maxFrames || total > maxWireBytes {
				done <- errFrameTooLarge
				return
			}
			select {
			case frames <- f:
			case <-ctx.Done():
				done <- ctx.Err()
				return
			}
		}
	}()
	var res turnResult
	var graceC <-chan time.Time
	seen := false
	for {
		select {
		case f, ok := <-frames:
			if !ok {
				err := <-done
				if err != nil {
					if seen && res.Completed && res.Text != "" {
						return res, nil
					}
					return turnResult{}, &turnError{Class: failTransport, Accepted: true, Cause: "stream broke"}
				}
				if e := classifyStatus(http.StatusOK, resp.Trailer, a.now()); e != nil {
					if e.Class == failQuota || e.Class == failAuth || e.Class == failQuotaLow {
						e.Accepted = seen && res.Text != ""
					}
					return turnResult{}, e
				}
				if !seen {
					return turnResult{}, &turnError{Class: failProtocol, Accepted: true, Cause: "empty stream"}
				}
				return res, nil
			}
			info, ok, err := decodeFrame(f)
			if err != nil {
				return turnResult{}, &turnError{Class: failProtocol, Accepted: true, Cause: "frame"}
			}
			if !ok {
				continue
			}
			seen = true
			if e := checkMode(info, r.Mode, strict); e != nil {
				return turnResult{}, e
			}
			if info.HasText {
				res.Text = info.Text
			}
			if info.Attribution != "" {
				res.Attribution = info.Attribution
			}
			if info.ConversationID != "" {
				res.ConversationID = info.ConversationID
			}
			if len(info.Images) > 0 {
				res.Images = info.Images
			}
			if info.Completed && !res.Completed {
				res.Completed = true
				graceC = time.After(completeGrace)
			}
		case <-graceC:
			if res.Text != "" || len(res.Images) > 0 {
				return res, nil
			}
			graceC = nil
		case <-ctx.Done():
			if seen && res.Completed && (res.Text != "" || len(res.Images) > 0) {
				return res, nil
			}
			return turnResult{}, &turnError{Class: failTransport, Accepted: true, Cause: "timeout"}
		}
	}
}

var (
	quotaReasons = map[uint64]string{2: failQuota, 3: failQuota, 6: failQuota, 8: failQuotaLow}
	wordRes      = map[string]*regexp.Regexp{}
)

func wordRe(w string) *regexp.Regexp {
	if re, ok := wordRes[w]; ok {
		return re
	}
	return regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(w) + `\b`)
}

func init() {
	for _, m := range Models {
		if m.Mode.Attribution != "" {
			wordRes[m.Mode.Attribution] = regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(m.Mode.Attribution) + `\b`)
		}
	}
}

// checkMode is the answer proving it came from the model asked: a quota downgrade rests the account, any other
// downgrade, fallback or another mode is refused (never shown as the model's answer), as is a refusal. With strict
// false (image generation) only quota and refusals are checked.
func checkMode(info frameInfo, want Mode, strict bool) *turnError {
	if class, ok := quotaReasons[info.DowngradeReason]; ok {
		return &turnError{Class: class, Cause: "downgrade reason " + strconv.FormatUint(info.DowngradeReason, 10)}
	}
	if info.Refused {
		return &turnError{Class: failRefused, Accepted: true}
	}
	if !strict {
		return nil
	}
	resolved := info.HasMode && (info.Mode != 0 || info.HasText || info.Completed)
	switch {
	case info.DowngradeReason != 0 || info.Fallback == 1:
		return &turnError{Class: failDowngrade, Accepted: true, Cause: "fallback"}
	case resolved && info.Mode != 0 && info.Mode != want.Category:
		return &turnError{Class: failDowngrade, Accepted: true, Cause: "mode " + strconv.FormatUint(info.Mode, 10)}
	case want.Attribution != "" && info.Attribution != "" && (info.HasText || info.Completed || info.Mode != 0) &&
		!wordRe(want.Attribution).MatchString(info.Attribution):
		return &turnError{Class: failDowngrade, Accepted: true, Cause: "attribution"}
	}
	return nil
}

// classifyStatus reads an HTTP status and gRPC status (headers, or trailers at the end): nil when both say OK or
// say nothing.
func classifyStatus(httpStatus int, h http.Header, now time.Time) *turnError {
	g := -1
	if v := strings.TrimSpace(h.Get("grpc-status")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > 16 {
			return &turnError{Class: failProtocol, HTTPStatus: httpStatus, Cause: "grpc-status"}
		}
		g = n
	}
	e := &turnError{HTTPStatus: httpStatus, GRPCStatus: g}
	switch {
	case httpStatus == http.StatusTooManyRequests || g == 8:
		e.Class, e.RetryAfter = failQuota, retryAfter(h, now)
		if e.RetryAfter == 0 {
			e.RetryAfter = CoolRateLimited
		}
	case httpStatus == http.StatusUnauthorized || httpStatus == http.StatusForbidden || g == 7 || g == 16:
		e.Class = failAuth
	case httpStatus == http.StatusServiceUnavailable || g == 14:
		e.Class = failUnavailable
	case httpStatus != http.StatusOK:
		e.Class, e.Cause = failProtocol, "http status"
	case g > 0:
		e.Class, e.Cause, e.Accepted = failProtocol, "grpc status "+strconv.Itoa(g), true
	default:
		return nil
	}
	return e
}

func retryAfter(h http.Header, now time.Time) time.Duration {
	v := strings.TrimSpace(h.Get("retry-after"))
	if v == "" {
		return 0
	}
	if n, err := strconv.ParseFloat(v, 64); err == nil && n > 0 && n < 7*24*3600 {
		return time.Duration(n * float64(time.Second))
	}
	if t, err := http.ParseTime(v); err == nil && t.After(now) {
		return t.Sub(now)
	}
	return 0
}
