package chaos

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newFake(bodies ...string) *fakeStripe {
	return &fakeStripe{secret: testSecret, bodies: bodies}
}

func TestSigningMatchesAnIndependentHMAC(t *testing.T) {
	body := []byte(`{"id":"evt_1",  "spaced":  true}`)
	mac := hmac.New(sha256.New, []byte("whsec_vector"))
	mac.Write([]byte("1700000000." + string(body)))
	want := "t=1700000000,v1=" + hex.EncodeToString(mac.Sum(nil))

	assert.Equal(t, want, Sign("whsec_vector", 1700000000, body))
	assert.True(t, Verify("whsec_vector", want+",v0=deadbeef", body, time.Unix(1700000100, 0)))
	assert.False(t, Verify("whsec_vector", want, body, time.Unix(1700000000+601, 0)), "outside the tolerance")
	assert.False(t, Verify("whsec_other", want, body, time.Unix(1700000100, 0)))
	assert.False(t, Verify("whsec_vector", "v1=abc", body, time.Unix(1700000100, 0)))
}

func TestDuplicateKeepsIDAndBodyWithFreshValidTimestamps(t *testing.T) { // A1, A5
	app := newFixtureApp(t, testSecret)
	f := newFake(eventBody("evt_1", "invoice.paid", false))
	res := execRun(t, baseOptions(f, app.url()))

	require.Equal(t, ExitPassed, res.code, res.stderr)
	calls := app.snapshot()
	require.GreaterOrEqual(t, len(calls), 3)
	first, second := calls[1], calls[2] // baseline is calls[0]
	assert.Equal(t, first.body, second.body)
	assert.Contains(t, string(first.body), `"id":"evt_1"`)
	assert.NotEqual(t, first.t, second.t)
	assert.True(t, Verify(testSecret, first.header, first.body, time.Now()))
	assert.True(t, Verify(testSecret, second.header, second.body, time.Now()))
	assert.Equal(t, FindingNone, findingOf(decodeSummary(t, res.stdout), scheduleDup))
}

func TestSignatureCarriesOnlyTAndV1OverTheStoredBytes(t *testing.T) {
	app := newFixtureApp(t, testSecret)
	raw := "{\"id\":\"evt_raw\",\"livemode\":false,\n  \"type\":\"a.b\"  ,\"k\":\"" + bodyMarker + "\"}"
	res := execRun(t, baseOptions(newFake(raw), app.url()))
	require.Equal(t, ExitPassed, res.code, res.stderr)
	for _, c := range app.snapshot() {
		assert.Equal(t, raw, string(c.body))
		parts := strings.Split(c.header, ",")
		require.Len(t, parts, 2)
		assert.True(t, strings.HasPrefix(parts[0], "t="))
		assert.True(t, strings.HasPrefix(parts[1], "v1="))
	}
}

func TestBurstStartsWithinFiftyMilliseconds(t *testing.T) { // A3
	app := newFixtureApp(t, testSecret)
	res := execRun(t, baseOptions(newFake(eventBody("evt_1", "a.b", false)), app.url()))
	require.Equal(t, ExitPassed, res.code, res.stderr)

	calls := app.snapshot()
	// baseline 1, duplicate 2, reorder 1, then 5 copies x repeat 2, then stale 1
	require.Len(t, calls, 1+2+1+10+1)
	for burst := range 2 {
		group := calls[4+burst*5 : 4+burst*5+5]
		spread := group[len(group)-1].at.Sub(group[0].at)
		assert.Less(t, spread, 50*time.Millisecond)
	}
}

func TestStaleSignatureAcceptedIsAFinding(t *testing.T) { // A4
	app := newFixtureApp(t, testSecret)
	app.acceptStale = true
	res := execRun(t, baseOptions(newFake(eventBody("evt_1", "a.b", false)), app.url()))

	assert.Equal(t, ExitFinding, res.code)
	s := decodeSummary(t, res.stdout)
	assert.Equal(t, "failed", s.Status)
	assert.Equal(t, FindingStale, findingOf(s, scheduleStal))
	assert.Equal(t, FindingNone, findingOf(s, scheduleBur))
}

func TestStrictAppPasses(t *testing.T) { // A5
	app := newFixtureApp(t, testSecret)
	res := execRun(
		t,
		baseOptions(newFake(eventBody("evt_1", "a.b", false), eventBody("evt_2", "c.d", false)), app.url()),
	)
	require.Equal(t, ExitPassed, res.code, res.stderr)
	s := decodeSummary(t, res.stdout)
	assert.Equal(t, "passed", s.Status)
	assert.Equal(t, "stripe", s.Provider)
	assert.Equal(t, 2, s.EventCount)
	assert.Equal(t, []string{"a.b", "c.d"}, s.EventTypes)
	assert.Equal(t, int64(7341), s.Seed)
	assert.Equal(t, "vtest", s.CLIVersion)
	assert.Len(t, s.Schedules, 5)
	assert.Contains(t, s.Rerun, "echopoint chaos stripe --forward-to "+app.url()+" --seed 7341")
}

func TestLiveOrUnknownLivemodeStopsEverything(t *testing.T) { // A7
	for name, body := range map[string]string{
		"true":       eventBody("evt_1", "a.b", true),
		"absent":     eventBody("evt_1", "a.b", nil),
		"unparsable": "{not json",
		"null":       eventBody("evt_1", "a.b", "null"),
	} {
		t.Run(name, func(t *testing.T) {
			app := newFixtureApp(t, testSecret)
			res := execRun(t, baseOptions(newFake(body), app.url()))
			assert.Equal(t, ExitUsage, res.code)
			assert.Empty(t, app.snapshot(), "nothing is delivered")
			assert.Empty(t, res.stdout)
			assert.Contains(t, res.stderr, "live-mode")
		})
	}
}

func TestMissingStripeCLIPrintsTheHint(t *testing.T) { // A8
	app := newFixtureApp(t, testSecret)
	f := newFake()
	f.installErr = errors.New(InstallHint)
	res := execRun(t, baseOptions(f, app.url()))
	assert.Equal(t, ExitUsage, res.code)
	assert.Contains(t, res.stderr, "https://docs.stripe.com/stripe-cli")
	assert.Zero(t, f.secretCalls)
	assert.Empty(t, app.snapshot())
}

func TestRemoteTargetsAreRefusedBeforeAnyConnection(t *testing.T) { // A9
	f := newFake(eventBody("evt_1", "a.b", false))
	for name, tc := range map[string]struct {
		url      string
		resolver Resolver
	}{
		"remote ip":    {"http://203.0.113.9:8080/hook", nil},
		"private ip":   {"http://10.1.2.3/hook", nil},
		"unspecified":  {"http://0.0.0.0/hook", nil},
		"scheme":       {"ftp://127.0.0.1/hook", nil},
		"credentials":  {"http://u:p@127.0.0.1/hook", nil},
		"name to 10.x": {"http://app.internal/hook", func(context.Context, string) ([]net.IP, error) { return []net.IP{net.ParseIP("10.0.0.7")}, nil }},
		"mixed answers": {"http://app.internal/hook", func(context.Context, string) ([]net.IP, error) {
			return []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("10.0.0.7")}, nil
		}},
		"no answers":     {"http://app.internal/hook", func(context.Context, string) ([]net.IP, error) { return nil, nil }},
		"resolve failed": {"http://app.internal/hook", func(context.Context, string) ([]net.IP, error) { return nil, errors.New("nxdomain") }},
	} {
		t.Run(name, func(t *testing.T) {
			o := baseOptions(f, tc.url)
			o.Resolver = tc.resolver
			res := execRun(t, o)
			assert.Equal(t, ExitUsage, res.code)
			assert.Empty(t, res.stdout)
		})
	}
	assert.Zero(t, f.secretCalls, "refused before stripe is touched")
	assert.Zero(t, f.listenCalls)
}

func TestLoopbackNamesAndLiteralsAreAccepted(t *testing.T) {
	for _, raw := range []string{"http://127.0.0.1:1/x", "http://127.9.9.9/x", "http://[::1]:3000/x", "https://localhost/x"} {
		_, err := ParseTarget(t.Context(), raw, loopbackResolver)
		assert.NoError(t, err, raw)
	}
}

func TestRedirectsAreRefusedAndNotFollowed(t *testing.T) { // A9
	var hits atomic.Int32
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer elsewhere.Close()
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL, http.StatusTemporaryRedirect)
	}))
	defer redirector.Close()

	res := execRun(t, baseOptions(newFake(eventBody("evt_1", "a.b", false)), redirector.URL))
	assert.Equal(t, ExitUsage, res.code)
	assert.Zero(t, hits.Load(), "the redirect target never receives a connection")
}

func TestProxyEnvironmentIsIgnored(t *testing.T) {
	var proxied atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { proxied.Add(1) }))
	defer proxy.Close()
	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("http_proxy", proxy.URL)
	t.Setenv("NO_PROXY", "")
	app := newFixtureApp(t, testSecret)
	res := execRun(t, baseOptions(newFake(eventBody("evt_1", "a.b", false)), app.url()))
	assert.Equal(t, ExitPassed, res.code, res.stderr)
	assert.Zero(t, proxied.Load())
}

func TestBaselineRejectionStopsBeforeFaults(t *testing.T) { // A11
	app := newFixtureApp(t, "whsec_a_different_secret")
	res := execRun(
		t,
		baseOptions(newFake(eventBody("evt_1", "a.b", false), eventBody("evt_2", "a.b", false)), app.url()),
	)
	assert.Equal(t, ExitUsage, res.code)
	assert.Len(t, app.snapshot(), 1, "stops at the first rejected baseline delivery")
	assert.Contains(t, res.stderr, "may verify with a different secret than stripe listen")
	assert.Empty(t, res.stdout)
}

func TestEventsFilterIsPassedToStripeListen(t *testing.T) { // A13
	app := newFixtureApp(t, testSecret)
	f := newFake(eventBody("evt_1", "invoice.paid", false))
	o := baseOptions(f, app.url())
	o.Events = []string{"invoice.paid", "checkout.session.completed"}
	res := execRun(t, o)
	require.Equal(t, ExitPassed, res.code, res.stderr)
	assert.Equal(t, []string{"invoice.paid", "checkout.session.completed"}, f.events)
	assert.True(t, strings.HasPrefix(f.forwardTo, "http://127.0.0.1:"))
}

func TestForeignEventsWithInvalidSignaturesAreIgnored(t *testing.T) {
	app := newFixtureApp(t, testSecret)
	col := newCollector(testSecret, time.Now, func(error) {})
	srv := httptest.NewServer(col)
	defer srv.Close()
	req, _ := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader(eventBody("evt_x", "a.b", false)))
	req.Header.Set(signatureHeader, Sign("whsec_wrong", time.Now().Unix(), []byte(eventBody("evt_x", "a.b", false))))
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	assert.Zero(t, col.count())
	assert.Empty(t, app.snapshot())
}

func TestNothingLeaksIntoOutput(t *testing.T) {
	for _, format := range []string{"json", "table"} {
		t.Run(format, func(t *testing.T) {
			app := newFixtureApp(t, testSecret)
			app.acceptStale = true
			app.handlerAfter = func(w http.ResponseWriter, _ *http.Request, _ []byte) {
				_, _ = w.Write([]byte("APP_RESPONSE_TEXT"))
			}
			o := baseOptions(newFake(eventBody("evt_1", "a.b", false)), app.url())
			if format == "table" {
				o.Format = "table"
			}
			res := execRun(t, o)
			all := res.stdout + res.stderr
			for _, secret := range []string{testSecret, "whsec_", bodyMarker, "APP_RESPONSE_TEXT", "v1="} {
				assert.NotContains(t, all, secret)
			}
			if format == "json" {
				decodeSummary(t, res.stdout)
			}
		})
	}
}

func TestSeededShuffleIsDeterministic(t *testing.T) {
	var events []Event
	for i := range 12 {
		events = append(events, Event{ID: string(rune('a' + i))})
	}
	one, two := shuffled(events, 99), shuffled(events, 99)
	assert.Equal(t, one, two)
	assert.NotEqual(t, events, one)
	assert.NotEqual(t, one, shuffled(events, 100))
	assert.Equal(t, "a", events[0].ID, "the window itself is not reordered")
}

func TestReorderDeliversTheSeededOrder(t *testing.T) {
	var bodies []string
	var events []Event
	for _, id := range []string{"evt_1", "evt_2", "evt_3", "evt_4", "evt_5", "evt_6"} {
		bodies = append(bodies, eventBody(id, "a.b", false))
		events = append(events, Event{ID: id})
	}
	order := func() []string {
		app := newFixtureApp(t, testSecret)
		o := baseOptions(newFake(bodies...), app.url())
		o.Repeat = 1
		require.Equal(t, ExitPassed, execRun(t, o).code)
		calls := app.snapshot()
		start := 6 + 12 // baseline, duplicates
		var ids []string
		for _, c := range calls[start : start+6] {
			ids = append(ids, string(c.body[7 : 12+1-1+0])[:0]+idOf(c.body))
		}
		return ids
	}
	first := order()
	assert.Equal(t, first, order())
	var want []string
	for _, e := range shuffled(events, 7341) {
		want = append(want, e.ID)
	}
	assert.Equal(t, want, first)
}

func idOf(body []byte) string {
	s := string(body)
	i := strings.Index(s, `"id":"`) + len(`"id":"`)
	return s[i : i+strings.Index(s[i:], `"`)]
}

func TestRepeatMustBePositive(t *testing.T) {
	app := newFixtureApp(t, testSecret)
	o := baseOptions(newFake(), app.url())
	o.Repeat = -1
	assert.Equal(t, ExitUsage, execRun(t, o).code)
}
