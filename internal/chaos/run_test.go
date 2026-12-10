package chaos

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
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
	first, second := calls[10], calls[11] // burst (2 x 5 copies) comes first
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
	// 5 copies x repeat 2, then duplicate 2, then stale 1
	require.Len(t, calls, 10+2+1)
	for burst := range 2 {
		group := calls[burst*5 : burst*5+5]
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
	require.Len(t, s.Schedules, 3)
	for i, name := range []string{scheduleBur, scheduleDup, scheduleStal} {
		assert.Equal(t, name, s.Schedules[i].Name)
	}
	assert.Equal(
		t,
		"echopoint chaos stripe --forward-to "+app.url()+" --repeat 2",
		s.Rerun,
		"a default run has no seed",
	)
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

func TestFirstBurstWaveWithNo2xxStopsTheRunWithTheStatus(t *testing.T) { // A11
	for status, hint := range map[int]bool{400: true, 401: true, 403: true, 500: false, 404: false} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			app := newFixtureApp(t, testSecret)
			app.status = status
			res := execRun(
				t,
				baseOptions(newFake(eventBody("evt_1", "a.b", false), eventBody("evt_2", "a.b", false)), app.url()),
			)
			assert.Equal(t, ExitUsage, res.code)
			assert.Len(t, app.snapshot(), burstCopies, "stops after the first wave")
			assert.Contains(t, res.stderr, "HTTP "+strconv.Itoa(status))
			assert.Equal(t, hint, strings.Contains(res.stderr, "different secret than stripe listen"), res.stderr)
			assert.Empty(t, res.stdout)
		})
	}
}

func TestBurstIsNotStoppedWhenSomeCopyIsAccepted(t *testing.T) {
	app := newFixtureApp(t, testSecret)
	var n atomic.Int32
	app.handlerAfter = func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		if n.Add(1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}
	res := execRun(t, baseOptions(newFake(eventBody("evt_1", "a.b", false)), app.url()))
	assert.Equal(t, ExitFinding, res.code, res.stderr)
	assert.Equal(t, FindingStatus, findingOf(decodeSummary(t, res.stdout), scheduleBur))
}

func TestScheduleBaselineSendsEachEventOnceAndStopsAtARejection(t *testing.T) {
	app := newFixtureApp(t, testSecret)
	o := baseOptions(newFake(eventBody("evt_1", "a.b", false), eventBody("evt_2", "a.b", false)), app.url())
	o.Schedule = ScheduleBaseline
	res := execRun(t, o)
	require.Equal(t, ExitPassed, res.code, res.stderr)
	assert.Len(t, app.snapshot(), 2)
	s := decodeSummary(t, res.stdout)
	require.Len(t, s.Schedules, 1)
	assert.Equal(t, scheduleBase, s.Schedules[0].Name)
	assert.Equal(t, "echopoint chaos stripe --forward-to "+app.url()+" --schedule baseline --repeat 2", s.Rerun)

	rejecting := newFixtureApp(t, "whsec_a_different_secret")
	o = baseOptions(newFake(eventBody("evt_1", "a.b", false), eventBody("evt_2", "a.b", false)), rejecting.url())
	o.Schedule = ScheduleBaseline
	res = execRun(t, o)
	assert.Equal(t, ExitUsage, res.code)
	assert.Len(t, rejecting.snapshot(), 1)
	assert.Contains(t, res.stderr, "HTTP 400")
}

func TestUnknownScheduleIsAUsageError(t *testing.T) {
	app := newFixtureApp(t, testSecret)
	o := baseOptions(newFake(), app.url())
	o.Schedule = "chaos"
	res := execRun(t, o)
	assert.Equal(t, ExitUsage, res.code)
	assert.Contains(t, res.stderr, "--schedule")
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
		for _, withCheck := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s check=%v", format, withCheck), func(t *testing.T) {
				app := newFixtureApp(t, testSecret)
				app.acceptStale = true
				app.handlerAfter = func(w http.ResponseWriter, _ *http.Request, _ []byte) {
					_, _ = w.Write([]byte("APP_RESPONSE_TEXT"))
				}
				o := baseOptions(newFake(eventBody("evt_1", "a.b", false)), app.url())
				if format == "table" {
					o.Format = "table"
				}
				if withCheck {
					// the app's /orders answers {"count":"APP_RESPONSE_VALUE_4242"}: the check fails
					o.CheckFile = writeFlow(t, ordersFlow(app.URL))
				}
				res := execRun(t, o)
				all := res.stdout + res.stderr
				for _, secret := range []string{
					testSecret, "whsec_", bodyMarker, "APP_RESPONSE_TEXT", responseMarker, "v1=", "actual=",
				} {
					assert.NotContains(t, all, secret)
				}
				if withCheck {
					assert.Contains(t, res.stderr, "check failed", "the check did fail and say so")
					assert.Contains(t, res.stderr, "expected=1")
				}
				if format == "json" {
					decodeSummary(t, res.stdout)
				}
			})
		}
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

func TestReorderDeliversTheSeededOrderAsTheFirstDelivery(t *testing.T) {
	var bodies []string
	var events []Event
	for _, id := range []string{"evt_1", "evt_2", "evt_3", "evt_4", "evt_5", "evt_6"} {
		bodies = append(bodies, eventBody(id, "a.b", false))
		events = append(events, Event{ID: id, Type: "a.b"})
	}
	order := func() []string {
		app := newFixtureApp(t, testSecret)
		o := baseOptions(newFake(bodies...), app.url())
		o.Schedule = ScheduleReorder
		res := execRun(t, o)
		require.Equal(t, ExitPassed, res.code, res.stderr)
		assert.Contains(t, res.stderr, "seed: 7341")
		s := decodeSummary(t, res.stdout)
		require.Len(t, s.Schedules, 1)
		assert.Equal(t, scheduleReo, s.Schedules[0].Name)
		assert.Contains(t, s.Rerun, "--schedule reorder --seed 7341")
		calls := app.snapshot()
		require.Len(t, calls, 6, "reorder is the only schedule and the first delivery")
		var ids []string
		for _, c := range calls {
			ids = append(ids, idOf(c.body))
		}
		return ids
	}
	first := order()
	assert.Equal(t, first, order())
	var want []string
	for _, e := range reorderSequence(events, 7341) {
		want = append(want, e.ID)
	}
	assert.Equal(t, want, first)
}

func TestReorderNeedsTwoEvents(t *testing.T) {
	app := newFixtureApp(t, testSecret)
	o := baseOptions(newFake(eventBody("evt_1", "a.b", false)), app.url())
	o.Schedule = ScheduleReorder
	res := execRun(t, o)
	assert.Equal(t, ExitUsage, res.code)
	assert.Contains(t, res.stderr, "at least two events")
	assert.Empty(t, app.snapshot(), "nothing is delivered and nothing is reported as tested")
	assert.Empty(t, res.stdout)
}

func TestSortByTypeBeforeShuffleMakesTheSeedIndependentOfArrivalOrder(t *testing.T) { // F7b
	mk := func(types ...string) []Event {
		var evs []Event
		for _, typ := range types {
			evs = append(evs, Event{ID: "id_" + typ, Type: typ})
		}
		return evs
	}
	sequence := func(evs []Event) string {
		var s []string
		for _, e := range reorderSequence(evs, 7341) {
			s = append(s, e.Type)
		}
		return strings.Join(s, ">")
	}
	assert.Equal(t, sequence(mk("A", "B", "C", "D")), sequence(mk("B", "A", "D", "C")))
	// the sort is stable: events of one type keep their arrival order
	same := []Event{{ID: "1", Type: "a"}, {ID: "2", Type: "a"}}
	assert.Equal(
		t,
		same,
		slices.SortedStableFunc(slices.Values(same), func(x, y Event) int { return strings.Compare(x.Type, y.Type) }),
	)
}

// An app that dedups by event id and keeps the last status it was told, with no
// ordering guard: the bug a reorder must expose (R2b).
type subscriptionApp struct {
	*httptest.Server
	mu     sync.Mutex
	seen   map[string]bool
	status string
}

func newSubscriptionApp(t *testing.T) *subscriptionApp {
	t.Helper()
	app := &subscriptionApp{seen: map[string]bool{}}
	app.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if !Verify(testSecret, r.Header.Get(signatureHeader), body, time.Now()) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var ev struct{ ID, Status string }
		_ = json.Unmarshal(body, &ev)
		app.mu.Lock()
		if !app.seen[ev.ID] {
			app.seen[ev.ID] = true
			app.status = ev.Status
		}
		app.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(app.Close)
	return app
}

func (a *subscriptionApp) finalStatus() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.status
}

func TestReorderAsTheFirstDeliveryExposesAnOrderingBugAndTheDefaultRunHasNoReorder(t *testing.T) { // R2b, R3
	created := `{"id":"evt_created","type":"customer.subscription.created","status":"incomplete","livemode":false}`
	updated := `{"id":"evt_updated","type":"customer.subscription.updated","status":"active","livemode":false}`
	evs := []Event{{ID: "evt_created", Type: "customer.subscription.created"},
		{ID: "evt_updated", Type: "customer.subscription.updated"}}
	seed := int64(0)
	for reorderSequence(evs, seed)[0].ID != "evt_updated" { // a seed that delivers the update first
		seed++
	}

	app := newSubscriptionApp(t)
	o := baseOptions(newFake(created, updated), app.URL)
	o.Schedule, o.Seed = ScheduleReorder, seed
	res := execRun(t, o)
	require.Equal(t, ExitPassed, res.code, res.stderr)
	assert.Equal(t, "incomplete", app.finalStatus(), "the subscription regressed: the bug is exposed")

	app = newSubscriptionApp(t)
	o = baseOptions(newFake(created, updated), app.URL)
	o.Seed = seed
	res = execRun(t, o)
	s := decodeSummary(t, res.stdout)
	for _, sc := range s.Schedules {
		assert.NotContains(t, []string{scheduleReo, scheduleBase}, sc.Name)
	}
	assert.Equal(t, "active", app.finalStatus(), "arrival order only: the default run does not claim to test ordering")
}

func TestEventTypesIsAlwaysAnArray(t *testing.T) {
	raw, err := json.Marshal(Summary{EventTypes: eventTypes([]Event{{ID: "evt_1"}})})
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"event_types":[]`)
}

func idOf(body []byte) string {
	s := string(body)
	i := strings.Index(s, `"id":"`) + len(`"id":"`)
	return s[i : i+strings.Index(s[i:], `"`)]
}

func TestRepeatMustBePositive(t *testing.T) {
	app := newFixtureApp(t, testSecret)
	for _, repeat := range []int{-1, 0} {
		o := baseOptions(newFake(), app.url())
		o.Repeat, o.RepeatSet = repeat, true
		assert.Equal(t, ExitUsage, execRun(t, o).code, repeat)
	}
}

func TestMissingForwardToIsAUsageError(t *testing.T) { // A7b
	res := execRun(t, baseOptions(newFake(), ""))
	assert.Equal(t, ExitUsage, res.code)
	assert.Contains(t, res.stderr, "--forward-to is required")
}

func TestEveryLoopbackAddressIsTriedInTurn(t *testing.T) { // F4, A2: localhost is [::1, 127.0.0.1]
	app := newFixtureApp(t, testSecret) // httptest binds 127.0.0.1 only
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(app.URL, "http://"))
	target := "http://localhost:" + port + "/webhook"
	dualStack := func(context.Context, string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("::1"), net.ParseIP("127.0.0.1")}, nil
	}

	parsed, err := ParseTarget(t.Context(), target, dualStack)
	require.NoError(t, err)
	assert.Len(t, parsed.IPs, 2)
	resp, err := parsed.Client().Post(target, "application/json", strings.NewReader("{}"))
	require.NoError(t, err)
	_ = resp.Body.Close()

	o := baseOptions(newFake(eventBody("evt_1", "a.b", false)), target)
	o.Resolver = dualStack
	res := execRun(t, o)
	assert.Equal(t, ExitPassed, res.code, res.stderr)
}
