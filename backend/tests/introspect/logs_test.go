package introspect_test

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"

	"sre-platform/backend/internal/introspect"
)

// --- CondenseLogs ------------------------------------------------------------

func TestCondenseLogs(t *testing.T) {
	long := strings.Repeat("x", 305)
	cut := strings.Repeat("x", 300) + "…"
	lines := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("line %d", i+1)
		}
		return out
	}
	cases := []struct {
		name         string
		raw          string
		maxLines     int
		want         string
		wantNoHeader bool
	}{
		{name: "short input is untouched and has no header", raw: "a\nb\nc\n", maxLines: 10, want: "a\nb\nc", wantNoHeader: true},
		{name: "no trailing newline is the same as one", raw: "a\nb", maxLines: 10, want: "a\nb", wantNoHeader: true},
		{name: "empty input stays empty", raw: "", maxLines: 10, want: "", wantNoHeader: true},
		{name: "a single newline is one empty line", raw: "\n", maxLines: 10, want: "", wantNoHeader: true},
		{name: "blank lines in the middle are kept", raw: "a\n\nb\n", maxLines: 10, want: "a\n\nb", wantNoHeader: true},
		{
			name: "a long line is cut to 300 runes plus an ellipsis and announced",
			raw:  "ok\n" + long + "\n", maxLines: 10,
			want: "[showing last 2 of 2 lines; 1 lines shortened]\nok\n" + cut,
		},
		{name: "a line of exactly 300 runes is not shortened", raw: strings.Repeat("y", 300), maxLines: 10, want: strings.Repeat("y", 300), wantNoHeader: true},
		{
			name: "consecutive identical lines collapse with a count and no header",
			raw:  "boom\nboom\nboom\nok\n", maxLines: 10,
			want: "boom  (x3)\nok", wantNoHeader: true,
		},
		{
			name: "identical lines that are not consecutive are not merged",
			raw:  "a\nb\na\n", maxLines: 10,
			want: "a\nb\na", wantNoHeader: true,
		},
		{
			name: "only the last maxLines lines are kept and the header says how many",
			raw:  strings.Join(lines(7), "\n"), maxLines: 3,
			want: "[showing last 3 of 7 lines; 0 lines shortened]\nline 5\nline 6\nline 7",
		},
		{
			name: "the cap applies after collapsing",
			raw:  "a\na\na\na\nb\nc\nd\n", maxLines: 3,
			want: "[showing last 3 of 4 lines; 0 lines shortened]\nb\nc\nd",
		},
		{
			name: "collapsing alone that fits the cap needs no header",
			raw:  "a\na\na\na\nb\n", maxLines: 2,
			want: "a  (x4)\nb", wantNoHeader: true,
		},
		{
			name: "lines that only differ after the cut collapse",
			raw:  long + "A\n" + long + "B\n", maxLines: 10,
			want: "[showing last 1 of 1 lines; 2 lines shortened]\n" + cut + "  (x2)",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := introspect.CondenseLogs(tc.raw, tc.maxLines, 300)
			if got != tc.want {
				t.Fatalf("CondenseLogs:\n got %q\nwant %q", got, tc.want)
			}
			if tc.wantNoHeader && strings.HasPrefix(got, "[showing") {
				t.Fatalf("unexpected header in %q", got)
			}
		})
	}
}

func TestCondenseLogs_NeverSplitsAMultiByteRune(t *testing.T) {
	// 4-byte runes: a byte cut at 300 would land inside one.
	raw := strings.Repeat("😀", 400) + "\n" + strings.Repeat("é", 299) + "\n"
	got := introspect.CondenseLogs(raw, 10, 300)
	if !utf8.ValidString(got) {
		t.Fatalf("output is not valid UTF-8: %q", got)
	}
	want := strings.Repeat("😀", 300) + "…"
	if !strings.Contains(got, want) {
		t.Fatalf("expected the emoji line cut to 300 runes plus an ellipsis, got %q", got)
	}
	if !strings.Contains(got, "\n"+strings.Repeat("é", 299)) || strings.Contains(got, strings.Repeat("é", 299)+"…") {
		t.Fatalf("a 299-rune line must be untouched, got %q", got)
	}
	if !strings.HasPrefix(got, "[showing last 2 of 2 lines; 1 lines shortened]\n") {
		t.Fatalf("unexpected header in %q", got)
	}
}

// --- GetPodLogs ---------------------------------------------------------------

// logClient serves logs for every pod's log request and records the options.
func logClient(logs string) *fake.Clientset {
	cs := fake.NewSimpleClientset()
	cs.PrependReactor("get", "pods", func(a clienttesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() != "log" {
			return false, nil, nil
		}
		return true, &runtime.Unknown{Raw: []byte(logs)}, nil
	})
	return cs
}

func lastLogOptions(t *testing.T, cs *fake.Clientset) *corev1.PodLogOptions {
	t.Helper()
	for i := len(cs.Actions()) - 1; i >= 0; i-- {
		a := cs.Actions()[i]
		if a.GetSubresource() == "log" {
			return a.(clienttesting.GenericAction).GetValue().(*corev1.PodLogOptions)
		}
	}
	t.Fatal("no log request was made")
	return nil
}

func TestGetPodLogs_ClampsTheTailAndBoundsTheBytes(t *testing.T) {
	cases := []struct {
		asked, want int64
	}{{0, 50}, {-5, 50}, {1, 1}, {50, 50}, {100, 100}, {101, 100}, {100000, 100}}
	for _, tc := range cases {
		cs := logClient("a\n")
		if _, err := introspect.GetPodLogs(bg, cs, "default", "web-1", "", tc.asked, false); err != nil {
			t.Fatalf("GetPodLogs(%d): %v", tc.asked, err)
		}
		opts := lastLogOptions(t, cs)
		if opts.TailLines == nil || *opts.TailLines != tc.want {
			t.Errorf("tail %d: TailLines = %v, want %d", tc.asked, opts.TailLines, tc.want)
		}
		if opts.LimitBytes == nil || *opts.LimitBytes != 256*1024 {
			t.Errorf("tail %d: LimitBytes = %v, want 262144", tc.asked, opts.LimitBytes)
		}
	}
}

func TestGetPodLogs_ContainerAndPreviousReachTheRequest(t *testing.T) {
	for _, previous := range []bool{false, true} {
		cs := logClient("a\n")
		if _, err := introspect.GetPodLogs(bg, cs, "default", "web-1", "app", 20, previous); err != nil {
			t.Fatalf("GetPodLogs: %v", err)
		}
		if opts := lastLogOptions(t, cs); opts.Container != "app" || opts.Previous != previous {
			t.Errorf("expected container app and previous=%v, got %+v", previous, opts)
		}
	}
}

func TestGetPodLogs_ReadsAtMostTheByteCapEvenWhenTheServerIgnoresLimitBytes(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 40000; i++ { // about 440 KB, well past the 256 KiB cap
		fmt.Fprintf(&b, "line-%05d\n", i)
	}
	cs := logClient(b.String())
	got, err := introspect.GetPodLogs(bg, cs, "default", "web-1", "", 100, false)
	if err != nil {
		t.Fatalf("GetPodLogs: %v", err)
	}
	if strings.Contains(got, "line-39999") {
		t.Fatalf("read past the 256 KiB cap: %q", got[len(got)-40:])
	}
	if !strings.Contains(got, "line-238") { // what a 262144-byte read reaches (about line 23830)
		t.Fatalf("expected lines from inside the cap, got %q", got)
	}
}

// When the cap cuts the read, the newest lines are the ones lost, and the
// model must be told, otherwise it reads the last line it sees as the latest.
func TestGetPodLogs_SaysSoWhenTheByteCapCutTheRead(t *testing.T) {
	cs := logClient(strings.Repeat("x", 300*1024) + "\nnewest\n")
	got, err := introspect.GetPodLogs(bg, cs, "default", "web-1", "", 100, false)
	if err != nil {
		t.Fatalf("GetPodLogs: %v", err)
	}
	first := strings.SplitN(got, "\n", 2)[0]
	if !strings.Contains(first, "256 KiB") || !strings.Contains(first, "newest lines may be missing") {
		t.Fatalf("first line should warn that newest lines may be missing, got %q", first)
	}
	if strings.Contains(got, "newest\n") || strings.HasSuffix(got, "newest") {
		t.Fatalf("the cut-off line must not appear: %q", got[len(got)-20:])
	}
}

func TestGetPodLogs_NoWarningWhenTheLogFitsTheCap(t *testing.T) {
	cs := logClient("a\nb\n")
	got, err := introspect.GetPodLogs(bg, cs, "default", "web-1", "", 100, false)
	if err != nil {
		t.Fatalf("GetPodLogs: %v", err)
	}
	if got != "a\nb" {
		t.Fatalf("got %q, want the plain two lines", got)
	}
}

func TestGetPodLogs_ReturnsTheCondensedLogs(t *testing.T) {
	cs := logClient("boom\nboom\nboom\n" + strings.Repeat("z", 400) + "\n")
	got, err := introspect.GetPodLogs(bg, cs, "default", "web-1", "", 50, false)
	if err != nil {
		t.Fatalf("GetPodLogs: %v", err)
	}
	want := "[showing last 2 of 2 lines; 1 lines shortened]\nboom  (x3)\n" + strings.Repeat("z", 300) + "…"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// --- GetPodEvents ---------------------------------------------------------------

func podEvent(name, pod, message string, last time.Time) *corev1.Event {
	return &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Name: name, Namespace: "default"},
		InvolvedObject: corev1.ObjectReference{Kind: "Pod", Namespace: "default", Name: pod},
		Reason:         "BackOff", Message: message, Type: "Warning", Count: 1,
		LastTimestamp: metav1.NewTime(last),
	}
}

func TestGetPodEvents_KeepsTheNewest20NewestFirst(t *testing.T) {
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	var objs []runtime.Object
	for i := 0; i < 30; i++ { // created oldest first, 30 events of one pod
		objs = append(objs, podEvent(fmt.Sprintf("e%02d", i), "web-1", fmt.Sprintf("msg-%02d", i), base.Add(time.Duration(i)*time.Minute)))
	}
	objs = append(objs, podEvent("other", "other-pod", "not mine", base.Add(time.Hour)))
	cs := fake.NewSimpleClientset(objs...)

	events, err := introspect.GetPodEvents(bg, cs, "default", "web-1")
	if err != nil {
		t.Fatalf("GetPodEvents: %v", err)
	}
	if len(events) != 20 {
		t.Fatalf("expected 20 events, got %d", len(events))
	}
	for i, ev := range events {
		if want := fmt.Sprintf("msg-%02d", 29-i); ev.Message != want {
			t.Fatalf("event %d is %q, want %q (newest first)", i, ev.Message, want)
		}
	}
}

func TestGetPodEvents_SortsByTimeNotByListOrderAndIsStable(t *testing.T) {
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	cs := fake.NewSimpleClientset(
		podEvent("a", "web-1", "old", base),
		podEvent("b", "web-1", "newest", base.Add(2*time.Hour)),
		podEvent("c", "web-1", "tie-first", base.Add(time.Hour)),
		podEvent("d", "web-1", "tie-second", base.Add(time.Hour)),
	)
	events, err := introspect.GetPodEvents(bg, cs, "default", "web-1")
	if err != nil {
		t.Fatalf("GetPodEvents: %v", err)
	}
	var got []string
	for _, ev := range events {
		got = append(got, ev.Message)
	}
	// The fake lists in name order (a, b, c, d); equal times keep that order.
	if want := "newest,tie-first,tie-second,old"; strings.Join(got, ",") != want {
		t.Fatalf("order = %v, want %s", got, want)
	}
}

func TestGetPodEvents_FallsBackToEventTimeForNewStyleEvents(t *testing.T) {
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	newStyle := podEvent("new", "web-1", "new-style", time.Time{})
	newStyle.LastTimestamp = metav1.Time{}
	newStyle.EventTime = metav1.NewMicroTime(base.Add(time.Hour))
	cs := fake.NewSimpleClientset(podEvent("old", "web-1", "old-style", base), newStyle)
	events, _ := introspect.GetPodEvents(bg, cs, "default", "web-1")
	if len(events) != 2 || events[0].Message != "new-style" {
		t.Fatalf("a new-style event must sort by EventTime, got %+v", events)
	}
}

func TestGetPodEvents_TruncatesEachMessageTo300Runes(t *testing.T) {
	long := strings.Repeat("😀", 400)
	cs := fake.NewSimpleClientset(
		podEvent("a", "web-1", long, time.Now()),
		podEvent("b", "web-1", "short", time.Now().Add(-time.Minute)),
	)
	events, err := introspect.GetPodEvents(bg, cs, "default", "web-1")
	if err != nil {
		t.Fatalf("GetPodEvents: %v", err)
	}
	if want := strings.Repeat("😀", 300) + "…"; events[0].Message != want {
		t.Fatalf("long message not cut to 300 runes + ellipsis: %d runes", utf8.RuneCountInString(events[0].Message))
	}
	if events[1].Message != "short" {
		t.Fatalf("short message changed: %q", events[1].Message)
	}
}
