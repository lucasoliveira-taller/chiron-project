package k8s

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"incidentcopilot/internal/core"
)

var (
	from = time.Date(2026, 12, 16, 13, 45, 0, 0, time.UTC)
	to   = time.Date(2026, 12, 16, 14, 10, 0, 0, time.UTC)
	in   = time.Date(2026, 12, 16, 13, 58, 30, 0, time.UTC) // inside the window
	out  = time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)   // before the window
)

func incident(labels map[string]string) core.Incident {
	return core.Incident{ID: "inc1", Alerts: []core.Alert{{Labels: labels}}}
}

func event(name, ns, typ, reason, msg string, at time.Time) *corev1.Event {
	return &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Name: name, Namespace: ns},
		InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: "checkout-abc", Namespace: ns},
		Type:           typ, Reason: reason, Message: msg, Count: 2,
		LastTimestamp: metav1.NewTime(at),
	}
}

func oomPod() *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "checkout-abc", Namespace: "demo", Labels: map[string]string{"app": "checkout"}},
		Status: corev1.PodStatus{
			Phase:     corev1.PodRunning,
			StartTime: &metav1.Time{Time: out},
			ContainerStatuses: []corev1.ContainerStatus{{
				Name: "checkout", RestartCount: 3,
				State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
				LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
					Reason: "OOMKilled", ExitCode: 137, FinishedAt: metav1.NewTime(in),
				}},
			}},
		},
	}
}

func replicaSet(name, revision, image string, created time.Time) *appsv1.ReplicaSet {
	isController := true
	return &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: "demo", CreationTimestamp: metav1.NewTime(created),
			Annotations:     map[string]string{revisionAnnotation: revision},
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: "checkout", Controller: &isController}},
		},
		Spec: appsv1.ReplicaSetSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "checkout", Image: image}},
		}}},
	}
}

func titles(ev []core.Evidence) []string {
	var out []string
	for _, e := range ev {
		out = append(out, e.Kind+" | "+e.Title)
	}
	return out
}

func find(ev []core.Evidence, kind, title string) (core.Evidence, bool) {
	for _, e := range ev {
		if e.Kind == kind && e.Title == title {
			return e, true
		}
	}
	return core.Evidence{}, false
}

func TestCollect(t *testing.T) {
	type want struct {
		kind, title string
		summary     []string // substrings of the summary
		absent      []string // substrings the summary must not contain
		timestamp   time.Time
	}
	tests := []struct {
		name    string
		labels  map[string]string
		objects []runtime.Object
		want    []want
	}{
		{
			name:   "OOMKilled pod and OOMKilling event",
			labels: map[string]string{"namespace": "demo", "pod": "checkout-abc"},
			objects: []runtime.Object{
				oomPod(),
				event("e1", "demo", corev1.EventTypeWarning, "OOMKilling", "Memory cgroup out of memory: Killed process 1 (checkout)", in),
			},
			want: []want{
				{"k8s_event", "Warning OOMKilling on demo/pod/checkout-abc", []string{"2026-12-16T13:58:30Z", "OOMKilling", "seen 2 times", "out of memory"}, nil, in},
				{"pod_status", "Pod demo/checkout-abc status", []string{"3 restarts", "waiting (CrashLoopBackOff)", "previously terminated at 2026-12-16T13:58:30Z reason OOMKilled exit code 137"}, []string{", terminated at"}, in},
			},
		},
		{
			name:   "current termination by OOM without a previous one",
			labels: map[string]string{"namespace": "demo", "pod": "job-1"},
			objects: []runtime.Object{&corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "job-1", Namespace: "demo"},
				Status: corev1.PodStatus{Phase: corev1.PodFailed, StartTime: &metav1.Time{Time: out}, ContainerStatuses: []corev1.ContainerStatus{{
					Name:  "worker",
					State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "OOMKilled", ExitCode: 137, FinishedAt: metav1.NewTime(in)}},
				}}},
			}},
			want: []want{{"pod_status", "Pod demo/job-1 status", []string{"phase Failed", "Container worker: 0 restarts, terminated at 2026-12-16T13:58:30Z reason OOMKilled exit code 137"}, []string{"previously"}, in}},
		},
		{
			name:   "init container state is included",
			labels: map[string]string{"namespace": "demo", "pod": "checkout-init"},
			objects: []runtime.Object{&corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "checkout-init", Namespace: "demo"},
				Status: corev1.PodStatus{
					Phase: corev1.PodPending, StartTime: &metav1.Time{Time: out},
					InitContainerStatuses: []corev1.ContainerStatus{{
						Name: "migrate", RestartCount: 2,
						State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
						LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "OOMKilled", ExitCode: 137, FinishedAt: metav1.NewTime(in)}},
					}},
					ContainerStatuses: []corev1.ContainerStatus{{Name: "checkout", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "PodInitializing"}}}},
				},
			}},
			want: []want{{"pod_status", "Pod demo/checkout-init status", []string{
				"Init container migrate: 2 restarts, waiting (CrashLoopBackOff), previously terminated at 2026-12-16T13:58:30Z reason OOMKilled exit code 137",
				"Container checkout: 0 restarts, waiting (PodInitializing)",
			}, nil, in}},
		},
		{
			name:   "pods matched by service label",
			labels: map[string]string{"namespace": "demo", "service": "checkout"},
			objects: []runtime.Object{
				oomPod(),
				&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "other", Namespace: "demo", Labels: map[string]string{"app": "other"}}},
			},
			want: []want{{"pod_status", "Pod demo/checkout-abc status", []string{"OOMKilled"}, nil, in}},
		},
		{
			name:   "events outside the window, of other namespaces or not Warning are left out",
			labels: map[string]string{"namespace": "demo"},
			objects: []runtime.Object{
				event("old", "demo", corev1.EventTypeWarning, "BackOff", "old", out),
				event("elsewhere", "prod", corev1.EventTypeWarning, "FailedScheduling", "elsewhere", in),
				event("normal", "demo", corev1.EventTypeNormal, "Pulled", "normal", in),
				event("kill", "demo", corev1.EventTypeWarning, "Killing", "kept", in),
			},
			want: []want{{"k8s_event", "Warning Killing on demo/pod/checkout-abc", []string{"kept"}, nil, in}},
		},
		{
			name:   "events at the window bounds are kept",
			labels: map[string]string{"namespace": "demo"},
			objects: []runtime.Object{
				event("at-from", "demo", corev1.EventTypeWarning, "BackOff", "from", from),
				event("at-to", "demo", corev1.EventTypeWarning, "Unhealthy", "to", to),
			},
			want: []want{
				{"k8s_event", "Warning BackOff on demo/pod/checkout-abc", []string{"from"}, nil, from},
				{"k8s_event", "Warning Unhealthy on demo/pod/checkout-abc", []string{"to"}, nil, to},
			},
		},
		{
			name:   "events.k8s.io series: last observation and count",
			labels: map[string]string{"namespace": "demo"},
			objects: []runtime.Object{&corev1.Event{
				ObjectMeta:     metav1.ObjectMeta{Name: "series", Namespace: "demo"},
				InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: "checkout-abc"},
				Type:           corev1.EventTypeWarning, Reason: "BackOff", Message: "restarting",
				EventTime: metav1.NewMicroTime(out), // first occurrence, before the window
				Series:    &corev1.EventSeries{Count: 7, LastObservedTime: metav1.NewMicroTime(in)},
			}},
			want: []want{{"k8s_event", "Warning BackOff on demo/pod/checkout-abc", []string{"seen 7 times", "2026-12-16T13:58:30Z"}, nil, in}},
		},
		{
			name:   "rollout inside the window is evidence, outside is not",
			labels: map[string]string{"namespace": "demo"},
			objects: []runtime.Object{
				replicaSet("checkout-old", "1", "checkout:v1", out),
				replicaSet("checkout-new", "2", "checkout:v2", in),
			},
			want: []want{{"rollout", "Rollout of deployment demo/checkout", []string{"2026-12-16T13:58:30Z", "revision 2", "checkout-new", "checkout=checkout:v2"}, nil, in}},
		},
		{
			name:    "alerts without namespace give no evidence",
			labels:  map[string]string{"alertname": "NodeDown"},
			objects: []runtime.Object{event("e1", "demo", corev1.EventTypeWarning, "BackOff", "x", in)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := Collector{Client: fake.NewClientset(tt.objects...)}
			ev, err := c.Collect(context.Background(), incident(tt.labels), from, to)
			if err != nil {
				t.Fatalf("Collect: %v", err)
			}
			if len(ev) != len(tt.want) {
				t.Fatalf("got %d evidence %v, want %d", len(ev), titles(ev), len(tt.want))
			}
			for _, w := range tt.want {
				e, ok := find(ev, w.kind, w.title)
				if !ok {
					t.Fatalf("missing %s %q in %v", w.kind, w.title, titles(ev))
				}
				if e.Source != core.SourceKubernetes {
					t.Errorf("source = %q", e.Source)
				}
				if !e.Timestamp.Equal(w.timestamp) {
					t.Errorf("%s timestamp = %s, want %s", w.title, e.Timestamp, w.timestamp)
				}
				for _, s := range w.summary {
					if !strings.Contains(e.Summary, s) {
						t.Errorf("%s summary %q does not contain %q", w.title, e.Summary, s)
					}
				}
				for _, s := range w.absent {
					if strings.Contains(e.Summary, s) {
						t.Errorf("%s summary %q contains %q", w.title, e.Summary, s)
					}
				}
			}
		})
	}
}

func TestCollectAPIErrors(t *testing.T) {
	tests := []struct {
		name     string
		resource string
		err      error
		wantErr  string
		wantKind string // evidence still returned by the other calls
	}{
		{"forbidden events", "events", apierrors.NewForbidden(schema.GroupResource{Resource: "events"}, "", errors.New("no RBAC")), "list events in namespace demo", "pod_status"},
		{"unreachable API on pods", "pods", errors.New("dial tcp: connection refused"), "list pods in namespace demo: dial tcp", "k8s_event"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := fake.NewClientset(oomPod(), event("e1", "demo", corev1.EventTypeWarning, "OOMKilling", "oom", in))
			client.PrependReactor("list", tt.resource, func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, tt.err
			})
			ev, err := Collector{Client: client}.Collect(context.Background(),
				incident(map[string]string{"namespace": "demo", "pod": "checkout-abc"}), from, to)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.wantErr)
			}
			if !errors.Is(err, tt.err) {
				t.Errorf("err does not wrap the API error: %v", err)
			}
			if len(ev) != 1 || ev[0].Kind != tt.wantKind {
				t.Errorf("evidence = %v, want one %s", titles(ev), tt.wantKind)
			}
		})
	}
}

func TestEventsCapped(t *testing.T) {
	var objs []runtime.Object
	for i := range maxEvents + 5 {
		objs = append(objs, event(fmt.Sprintf("e%02d", i), "demo", corev1.EventTypeWarning, fmt.Sprintf("R%02d", i), "x", from.Add(time.Duration(i)*time.Second)))
	}
	ev, err := Collector{Client: fake.NewClientset(objs...)}.Collect(context.Background(), incident(map[string]string{"namespace": "demo"}), from, to)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(ev) != maxEvents {
		t.Fatalf("got %d events, want %d", len(ev), maxEvents)
	}
	oldestKept := from.Add(5 * time.Second)
	for _, e := range ev {
		if e.Timestamp.Before(oldestKept) {
			t.Errorf("kept %s at %s, want only the %d most recent", e.Title, e.Timestamp, maxEvents)
		}
	}
}

func TestSummaryBounded(t *testing.T) {
	bigPod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "big", Namespace: "demo"}}
	for i := range 100 {
		st := corev1.ContainerStatus{
			Name:                 fmt.Sprintf("container-with-a-long-name-%03d", i),
			State:                corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "OOMKilled", ExitCode: 137, FinishedAt: metav1.NewTime(in)}},
			LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Error", ExitCode: 1, FinishedAt: metav1.NewTime(in)}},
		}
		bigPod.Status.InitContainerStatuses = append(bigPod.Status.InitContainerStatuses, st)
		bigPod.Status.ContainerStatuses = append(bigPod.Status.ContainerStatuses, st)
	}
	tests := []struct {
		name   string
		labels map[string]string
		object runtime.Object
	}{
		{"event message", map[string]string{"namespace": "demo"}, event("e1", "demo", corev1.EventTypeWarning, "BackOff", strings.Repeat("é", 5000), in)},
		{"pod with many containers", map[string]string{"namespace": "demo", "pod": "big"}, bigPod},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := Collector{Client: fake.NewClientset(tt.object)}
			ev, err := c.Collect(context.Background(), incident(tt.labels), from, to)
			if err != nil || len(ev) != 1 {
				t.Fatalf("Collect = %v, %v", titles(ev), err)
			}
			if n := len(ev[0].Summary); n > maxSummary {
				t.Errorf("summary is %d bytes, want <= %d", n, maxSummary)
			}
			if !strings.HasSuffix(ev[0].Summary, "…") {
				t.Errorf("truncated summary has no marker")
			}
		})
	}
}

func writeKubeconfig(t *testing.T, server string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kubeconfig")
	cfg := `apiVersion: v1
kind: Config
clusters:
- name: test
  cluster:
    server: ` + server + `
contexts:
- name: test
  context:
    cluster: test
    user: test
current-context: test
users:
- name: test
  user: {}
`
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestNewClient(t *testing.T) {
	valid := writeKubeconfig(t, "https://127.0.0.1:6443")
	invalid := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(invalid, []byte("not: [valid"), 0o600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(t.TempDir(), "absent")
	tests := []struct {
		name       string
		kubeconfig string
		wantErr    error // nil: a client is expected
		anyErr     bool
	}{
		{"no cluster and no KUBECONFIG", "", ErrNoCluster, true},
		{"valid kubeconfig", valid, nil, false},
		{"path list with a valid file", missing + string(filepath.ListSeparator) + valid, nil, false},
		{"unparsable kubeconfig", invalid, nil, true},
		{"missing kubeconfig", missing, nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Outside a cluster, even when the test runs in a pod.
			t.Setenv("KUBERNETES_SERVICE_HOST", "")
			t.Setenv("KUBERNETES_SERVICE_PORT", "")
			client, err := NewClient(tt.kubeconfig)
			switch {
			case !tt.anyErr && (err != nil || client == nil):
				t.Fatalf("NewClient = %v, %v; want a client", client, err)
			case tt.anyErr && err == nil:
				t.Fatalf("NewClient succeeded, want an error")
			case tt.wantErr != nil && !errors.Is(err, tt.wantErr):
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			case tt.anyErr && tt.wantErr == nil && errors.Is(err, ErrNoCluster):
				t.Fatalf("err = %v, want a kubeconfig error, not ErrNoCluster", err)
			}
		})
	}
}
