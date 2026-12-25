package fwdport

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/txn2/txeh"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/apimachinery/pkg/util/httpstream/spdy"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/kubernetes/scheme"
	restclient "k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/portforward"

	"github.com/txn2/kubefwd/pkg/fwdnet"
	"github.com/txn2/kubefwd/pkg/fwdpub"
)

// TestWaitUntilPodRunning_AlreadyRunning tests that a pod already running returns immediately
func TestWaitUntilPodRunning_AlreadyRunning(t *testing.T) {
	pod := &v1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-pod",
			Namespace: "default",
			UID:       types.UID("test-uid"),
		},
		Status: v1.PodStatus{
			Phase: v1.PodRunning,
		},
	}

	clientset := fake.NewClientset(pod)

	pfo := &PortForwardOpts{
		ClientSet: clientset,
		Namespace: "default",
		PodName:   "test-pod",
		Timeout:   10,
	}

	stopCh := make(chan struct{})
	defer close(stopCh)

	returnedPod, err := pfo.WaitUntilPodRunning(stopCh)
	if err != nil {
		t.Errorf("Expected no error, got: %v", err)
	}

	if returnedPod == nil {
		t.Fatal("Expected pod to be returned")
	}

	if returnedPod.Name != "test-pod" {
		t.Errorf("Expected pod name 'test-pod', got: %s", returnedPod.Name)
	}
}

// TestWaitUntilPodRunning_PendingToRunning tests waiting for a pod to transition from Pending to Running
func TestWaitUntilPodRunning_PendingToRunning(t *testing.T) {
	pod := &v1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-pod",
			Namespace: "default",
			UID:       types.UID("test-uid"),
		},
		Status: v1.PodStatus{
			Phase: v1.PodPending,
		},
	}

	clientset := fake.NewClientset(pod)
	fakeWatcher := watch.NewFake()

	clientset.PrependWatchReactor("pods", k8stesting.DefaultWatchReactor(fakeWatcher, nil))

	pfo := &PortForwardOpts{
		ClientSet: clientset,
		Namespace: "default",
		PodName:   "test-pod",
		Timeout:   10,
	}

	stopCh := make(chan struct{})
	defer close(stopCh)

	var wg sync.WaitGroup
	var returnedPod *v1.Pod
	var err error

	wg.Add(1)
	go func() {
		defer wg.Done()
		returnedPod, err = pfo.WaitUntilPodRunning(stopCh)
	}()

	// Give time for watch to start
	time.Sleep(50 * time.Millisecond)

	// Simulate pod becoming Running
	runningPod := pod.DeepCopy()
	runningPod.Status.Phase = v1.PodRunning
	fakeWatcher.Modify(runningPod)

	wg.Wait()

	if err != nil {
		t.Errorf("Expected no error, got: %v", err)
	}

	if returnedPod == nil {
		t.Fatal("Expected pod to be returned")
	}

	if returnedPod.Status.Phase != v1.PodRunning {
		t.Errorf("Expected pod phase Running, got: %v", returnedPod.Status.Phase)
	}
}

// TestWaitUntilPodRunning_Timeout tests that waiting times out correctly
func TestWaitUntilPodRunning_Timeout(t *testing.T) {
	pod := &v1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-pod",
			Namespace: "default",
			UID:       types.UID("test-uid"),
		},
		Status: v1.PodStatus{
			Phase: v1.PodPending,
		},
	}

	clientset := fake.NewClientset(pod)
	fakeWatcher := watch.NewFake()

	clientset.PrependWatchReactor("pods", k8stesting.DefaultWatchReactor(fakeWatcher, nil))

	pfo := &PortForwardOpts{
		ClientSet: clientset,
		Namespace: "default",
		PodName:   "test-pod",
		Timeout:   1, // 1 second timeout
	}

	stopCh := make(chan struct{})
	defer close(stopCh)

	start := time.Now()
	returnedPod, err := pfo.WaitUntilPodRunning(stopCh)
	elapsed := time.Since(start)

	// Should timeout after ~1 second
	if elapsed < 900*time.Millisecond || elapsed > 2*time.Second {
		t.Errorf("Expected timeout around 1 second, took: %v", elapsed)
	}

	// On timeout, returns nil, nil (not an error)
	if err != nil {
		t.Errorf("Expected nil error on timeout, got: %v", err)
	}

	if returnedPod != nil {
		t.Error("Expected nil pod on timeout")
	}
}

// TestWaitUntilPodRunning_StopChannel tests that stop channel cancels waiting
func TestWaitUntilPodRunning_StopChannel(t *testing.T) {
	pod := &v1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-pod",
			Namespace: "default",
			UID:       types.UID("test-uid"),
		},
		Status: v1.PodStatus{
			Phase: v1.PodPending,
		},
	}

	clientset := fake.NewClientset(pod)
	fakeWatcher := watch.NewFake()

	clientset.PrependWatchReactor("pods", k8stesting.DefaultWatchReactor(fakeWatcher, nil))

	pfo := &PortForwardOpts{
		ClientSet: clientset,
		Namespace: "default",
		PodName:   "test-pod",
		Timeout:   60, // Long timeout
	}

	stopCh := make(chan struct{})

	var wg sync.WaitGroup
	var returnedPod *v1.Pod
	var err error

	wg.Add(1)
	go func() {
		defer wg.Done()
		returnedPod, err = pfo.WaitUntilPodRunning(stopCh)
	}()

	// Give time for watch to start
	time.Sleep(50 * time.Millisecond)

	// Close stop channel to cancel
	close(stopCh)

	wg.Wait()

	// Should return nil, nil when stopped
	if err != nil {
		t.Errorf("Expected nil error when stopped, got: %v", err)
	}

	if returnedPod != nil {
		t.Error("Expected nil pod when stopped")
	}
}

// TestWaitUntilPodRunning_PodNotFound tests behavior when pod doesn't exist
func TestWaitUntilPodRunning_PodNotFound(t *testing.T) {
	clientset := fake.NewClientset() // No pods

	pfo := &PortForwardOpts{
		ClientSet: clientset,
		Namespace: "default",
		PodName:   "nonexistent-pod",
		Timeout:   10,
	}

	stopCh := make(chan struct{})
	defer close(stopCh)

	returnedPod, err := pfo.WaitUntilPodRunning(stopCh)

	// Should return an error when pod not found
	if err == nil {
		t.Error("Expected error when pod not found")
	}

	if returnedPod != nil {
		t.Error("Expected nil pod when pod not found")
	}
}

// pendingPod returns a Pending test pod.
func pendingPod() *v1.Pod {
	return &v1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-pod",
			Namespace: "default",
			UID:       types.UID("test-uid"),
		},
		Status: v1.PodStatus{
			Phase: v1.PodPending,
		},
	}
}

// watchSequence hands out a fresh fake watcher per Watch call and records
// them, so a test can drive one watch to fail and the next one to succeed.
func watchSequence(clientset *fake.Clientset) <-chan *watch.FakeWatcher {
	watchers := make(chan *watch.FakeWatcher, 8)
	clientset.PrependWatchReactor("pods", func(k8stesting.Action) (bool, watch.Interface, error) {
		w := watch.NewFakeWithChanSize(2, false)
		watchers <- w
		return true, w, nil
	})
	return watchers
}

// nextWatcher waits for the wait loop to open another watch.
func nextWatcher(t *testing.T, watchers <-chan *watch.FakeWatcher) *watch.FakeWatcher {
	t.Helper()
	select {
	case w := <-watchers:
		return w
	case <-time.After(5 * time.Second):
		t.Fatal("Expected a new watch to be opened")
		return nil
	}
}

// TestWaitUntilPodRunning_WatchError_Rewatches tests that an ERROR event from
// the API server (an expired or not yet served resourceVersion, typically) does
// not fail the forward: the pod is read again and a fresh watch is opened.
func TestWaitUntilPodRunning_WatchError_Rewatches(t *testing.T) {
	pod := pendingPod()
	clientset := fake.NewClientset(pod)
	watchers := watchSequence(clientset)

	pfo := &PortForwardOpts{
		ClientSet: clientset,
		Namespace: "default",
		PodName:   "test-pod",
		Timeout:   10,
	}

	stopCh := make(chan struct{})
	defer close(stopCh)

	var wg sync.WaitGroup
	var returnedPod *v1.Pod
	var err error

	wg.Add(1)
	go func() {
		defer wg.Done()
		returnedPod, err = pfo.WaitUntilPodRunning(stopCh)
	}()

	first := nextWatcher(t, watchers)
	first.Error(&metav1.Status{
		Status:  metav1.StatusFailure,
		Reason:  metav1.StatusReasonExpired,
		Message: "too old resource version: 1 (2)",
	})

	second := nextWatcher(t, watchers)
	runningPod := pod.DeepCopy()
	runningPod.Status.Phase = v1.PodRunning
	second.Modify(runningPod)

	wg.Wait()

	if err != nil {
		t.Fatalf("Expected the watch to be re-established after an ERROR event, got: %v", err)
	}
	if returnedPod == nil || returnedPod.Status.Phase != v1.PodRunning {
		t.Fatal("Expected the Running pod to be returned")
	}
}

// TestWaitUntilPodRunning_WatchClosed_Rewatches tests that a watch stream the
// API server closes before the pod is Running is re-established.
func TestWaitUntilPodRunning_WatchClosed_Rewatches(t *testing.T) {
	pod := pendingPod()
	clientset := fake.NewClientset(pod)
	watchers := watchSequence(clientset)

	pfo := &PortForwardOpts{
		ClientSet: clientset,
		Namespace: "default",
		PodName:   "test-pod",
		Timeout:   10,
	}

	stopCh := make(chan struct{})
	defer close(stopCh)

	var wg sync.WaitGroup
	var returnedPod *v1.Pod
	var err error

	wg.Add(1)
	go func() {
		defer wg.Done()
		returnedPod, err = pfo.WaitUntilPodRunning(stopCh)
	}()

	first := nextWatcher(t, watchers)
	first.Stop() // the API server closed the stream

	second := nextWatcher(t, watchers)
	runningPod := pod.DeepCopy()
	runningPod.Status.Phase = v1.PodRunning
	second.Modify(runningPod)

	wg.Wait()

	if err != nil {
		t.Fatalf("Expected the watch to be re-established after the stream closed, got: %v", err)
	}
	if returnedPod == nil || returnedPod.Status.Phase != v1.PodRunning {
		t.Fatal("Expected the Running pod to be returned")
	}
}

// TestWaitUntilPodRunning_WatchError_TimesOut tests that a watch failing on
// every attempt still ends the wait at the timeout, as (nil, nil) like any
// other timeout.
func TestWaitUntilPodRunning_WatchError_TimesOut(t *testing.T) {
	pod := pendingPod()
	clientset := fake.NewClientset(pod)

	attempts := 0
	clientset.PrependWatchReactor("pods", func(k8stesting.Action) (bool, watch.Interface, error) {
		attempts++
		w := watch.NewFakeWithChanSize(1, false)
		w.Error(&metav1.Status{Status: metav1.StatusFailure, Message: "watch error"})
		return true, w, nil
	})

	pfo := &PortForwardOpts{
		ClientSet: clientset,
		Namespace: "default",
		PodName:   "test-pod",
		Timeout:   2,
	}

	stopCh := make(chan struct{})
	defer close(stopCh)

	start := time.Now()
	returnedPod, err := pfo.WaitUntilPodRunning(stopCh)
	elapsed := time.Since(start)

	if err != nil {
		t.Errorf("Expected nil error at the timeout, got: %v", err)
	}
	if returnedPod != nil {
		t.Error("Expected nil pod at the timeout")
	}
	if elapsed < 1900*time.Millisecond || elapsed > 4*time.Second {
		t.Errorf("Expected the wait to end at the 2s timeout, took: %v", elapsed)
	}
	if attempts < 2 {
		t.Errorf("Expected the watch to be retried until the timeout, got %d attempt(s)", attempts)
	}
}

// TestStop_IdempotentClose tests that Stop() can be called multiple times safely
func TestStop_IdempotentClose(t *testing.T) {
	pfo := &PortForwardOpts{
		ManualStopChan: make(chan struct{}),
		DoneChan:       make(chan struct{}),
	}

	// First stop should close the channel
	pfo.Stop()

	// Second stop should not panic
	pfo.Stop()

	// Third stop should not panic
	pfo.Stop()

	// Channel should be closed
	select {
	case <-pfo.ManualStopChan:
		// Good - channel is closed
	default:
		t.Error("ManualStopChan should be closed after Stop()")
	}
}

// TestStop_AlreadyDone tests that Stop() is no-op when DoneChan is already closed
func TestStop_AlreadyDone(t *testing.T) {
	pfo := &PortForwardOpts{
		ManualStopChan: make(chan struct{}),
		DoneChan:       make(chan struct{}),
	}

	// Close DoneChan first (simulating already finished)
	close(pfo.DoneChan)

	// Stop should be a no-op and not panic
	pfo.Stop()

	// ManualStopChan should still be open
	select {
	case <-pfo.ManualStopChan:
		t.Error("ManualStopChan should not be closed when DoneChan was already closed")
	default:
		// Good - channel is still open
	}
}

// TestStop_ConcurrentCalls tests thread safety of Stop()
func TestStop_ConcurrentCalls(t *testing.T) {
	pfo := &PortForwardOpts{
		ManualStopChan: make(chan struct{}),
		DoneChan:       make(chan struct{}),
	}

	var wg sync.WaitGroup
	numGoroutines := 100

	// Call Stop() from many goroutines concurrently
	for i := 0; i < numGoroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pfo.Stop() // Should not panic
		}()
	}

	wg.Wait()

	// Channel should be closed
	select {
	case <-pfo.ManualStopChan:
		// Good
	default:
		t.Error("ManualStopChan should be closed")
	}
}

// TestSanitizeHost tests hostname sanitization
func TestSanitizeHost_Comprehensive(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "simple hostname",
			input:    "my-service",
			expected: "my-service",
		},
		{
			name:     "with dots",
			input:    "my-service.namespace.cluster",
			expected: "my-service-namespace-cluster",
		},
		{
			name:     "with slashes",
			input:    "my-service/namespace/cluster",
			expected: "my-service-namespace-cluster",
		},
		{
			name:     "with colons",
			input:    "cluster:6443",
			expected: "cluster-6443",
		},
		{
			name:     "openshift context",
			input:    "service-name.namespace.project-name/cluster-name:6443/username",
			expected: "service-name-namespace-project-name-cluster-name-6443-username",
		},
		{
			name:     "leading dashes",
			input:    "---service",
			expected: "service",
		},
		{
			name:     "trailing dashes",
			input:    "service---",
			expected: "service",
		},
		{
			name:     "leading and trailing dashes",
			input:    "-----test-----",
			expected: "test",
		},
		{
			name:     "special characters",
			input:    "service@name#with$special%chars",
			expected: "service-name-with-special-chars",
		},
		{
			name:     "underscores",
			input:    "service_name_with_underscores",
			expected: "service-name-with-underscores",
		},
		{
			name:     "consecutive special chars",
			input:    "service...name///with:::special",
			expected: "service---name---with---special",
		},
		{
			name:     "uppercase",
			input:    "MyService.NAMESPACE",
			expected: "MyService-NAMESPACE",
		},
		{
			name:     "empty string",
			input:    "",
			expected: "",
		},
		{
			name:     "only special chars",
			input:    "---///---",
			expected: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := sanitizeHost(tt.input)
			if result != tt.expected {
				t.Errorf("sanitizeHost(%q) = %q, want %q", tt.input, result, tt.expected)
			}
		})
	}
}

// TestAddHosts_HostnameVariations tests hostname generation for different cluster/namespace combinations
// This test verifies the hostname building logic without actually writing to files
func TestAddHosts_HostnameVariations(t *testing.T) {
	tests := []struct {
		name       string
		clusterN   int
		namespaceN int
		domain     string
		service    string
		namespace  string
		context    string
		wantHosts  []string
	}{
		{
			name:       "local cluster, local namespace, no domain",
			clusterN:   0,
			namespaceN: 0,
			domain:     "",
			service:    "my-svc",
			namespace:  "default",
			context:    "minikube",
			wantHosts: []string{
				"my-svc",
				"my-svc.default",
				"my-svc.default.svc",
				"my-svc.default.svc.cluster.local",
			},
		},
		{
			name:       "local cluster, local namespace, with domain",
			clusterN:   0,
			namespaceN: 0,
			domain:     "example.com",
			service:    "my-svc",
			namespace:  "default",
			context:    "minikube",
			wantHosts: []string{
				"my-svc",
				"my-svc.example.com",
				"my-svc.default",
				"my-svc.default.svc",
			},
		},
		{
			name:       "remote cluster",
			clusterN:   1,
			namespaceN: 0,
			domain:     "",
			service:    "my-svc",
			namespace:  "default",
			context:    "production",
			wantHosts: []string{
				"my-svc.production",
				"my-svc.default.production",
			},
		},
		{
			name:       "remote namespace",
			clusterN:   0,
			namespaceN: 1,
			domain:     "",
			service:    "my-svc",
			namespace:  "other-ns",
			context:    "minikube",
			wantHosts: []string{
				"my-svc.other-ns",
				"my-svc.other-ns.svc",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Use createTempHostsFile helper from fwdport_hosts_test.go pattern
			hostFile, _, cleanup := createTempHostsFile(t)
			defer cleanup()

			pfo := &PortForwardOpts{
				Service:    tt.service,
				Namespace:  tt.namespace,
				Context:    tt.context,
				ClusterN:   tt.clusterN,
				NamespaceN: tt.namespaceN,
				Domain:     tt.domain,
				LocalIP:    []byte{127, 0, 0, 1},
				HostFile:   hostFile,
			}

			err := pfo.AddHosts()
			if err != nil {
				t.Fatalf("AddHosts failed: %v", err)
			}

			// Verify expected hosts were added
			for _, wantHost := range tt.wantHosts {
				found := false
				for _, gotHost := range pfo.Hosts {
					if gotHost == wantHost || gotHost == sanitizeHost(wantHost) {
						found = true
						break
					}
				}
				if !found {
					t.Errorf("Expected host %q not found in %v", wantHost, pfo.Hosts)
				}
			}
		})
	}
}

// TestPortForwardOpts_Fields tests that all expected fields are accessible
func TestPortForwardOpts_Fields(t *testing.T) {
	hosts, _ := txeh.NewHosts(&txeh.HostsConfig{})

	pfo := &PortForwardOpts{
		Service:        "test-service",
		PodName:        "test-pod",
		PodPort:        "8080",
		LocalPort:      "8080",
		LocalIP:        []byte{127, 0, 0, 1},
		Namespace:      "default",
		Context:        "minikube",
		ClusterN:       0,
		NamespaceN:     0,
		Domain:         "example.com",
		Timeout:        300,
		HostFile:       &HostFileWithLock{Hosts: hosts},
		ManualStopChan: make(chan struct{}),
		DoneChan:       make(chan struct{}),
	}

	// Verify fields
	if pfo.Service != "test-service" {
		t.Errorf("Service = %v, want test-service", pfo.Service)
	}
	if pfo.PodName != "test-pod" {
		t.Errorf("PodName = %v, want test-pod", pfo.PodName)
	}
	if pfo.Timeout != 300 {
		t.Errorf("Timeout = %v, want 300", pfo.Timeout)
	}
}

// TestWaitUntilPodRunning_ContextCancellation tests behavior with context
func TestWaitUntilPodRunning_ChannelClose(t *testing.T) {
	pod := &v1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-pod",
			Namespace: "default",
			UID:       types.UID("test-uid"),
		},
		Status: v1.PodStatus{
			Phase: v1.PodPending,
		},
	}

	clientset := fake.NewClientset(pod)
	fakeWatcher := watch.NewFake()

	clientset.PrependWatchReactor("pods", k8stesting.DefaultWatchReactor(fakeWatcher, nil))

	pfo := &PortForwardOpts{
		ClientSet: clientset,
		Namespace: "default",
		PodName:   "test-pod",
		Timeout:   60,
	}

	ctx, cancel := context.WithCancel(context.Background())
	stopCh := make(chan struct{})

	// Convert context to stop channel behavior
	go func() {
		<-ctx.Done()
		close(stopCh)
	}()

	var wg sync.WaitGroup
	var returnedPod *v1.Pod

	wg.Add(1)
	go func() {
		defer wg.Done()
		returnedPod, _ = pfo.WaitUntilPodRunning(stopCh)
	}()

	// Give time for watch to start
	time.Sleep(50 * time.Millisecond)

	// Cancel context
	cancel()

	wg.Wait()

	// Should return nil when canceled
	if returnedPod != nil {
		t.Error("Expected nil pod when context canceled")
	}
}

// backoffRecorder is a ServiceFWD that counts backoff resets.
type backoffRecorder struct{ resets atomic.Int32 }

func (*backoffRecorder) String() string           { return "svc.default.ctx" }
func (*backoffRecorder) SyncPodForwards(bool)     {}
func (r *backoffRecorder) ResetReconnectBackoff() { r.resets.Add(1) }

// newForwardFixture returns a forward to localPort whose API server accepts the
// port-forward connection, so only the local listener can fail.
func newForwardFixture(t *testing.T, localPort int) (*PortForwardOpts, *backoffRecorder) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := httpstream.Handshake(r, w, []string{portforward.PortForwardProtocolV1Name}); err != nil {
			return
		}
		conn := spdy.NewResponseUpgrader().UpgradeResponse(w, r, func(httpstream.Stream, <-chan struct{}) error { return nil })
		if conn != nil {
			<-conn.CloseChan()
		}
	}))
	t.Cleanup(server.Close)

	config := restclient.Config{
		Host: server.URL,
		ContentConfig: restclient.ContentConfig{
			GroupVersion:         &v1.SchemeGroupVersion,
			NegotiatedSerializer: scheme.Codecs.WithoutConversion(),
		},
	}
	restClient, err := restclient.RESTClientFor(&config)
	if err != nil {
		t.Fatalf("Failed to create REST client: %v", err)
	}

	// Stopping a forward removes its interface alias; keep that off the real one.
	fwdnet.SetManager(fwdnet.NewMockInterfaceManager())
	t.Cleanup(fwdnet.ResetManager)

	hostFile, _, cleanup := createTempHostsFile(t)
	t.Cleanup(cleanup)
	t.Cleanup(ResetGlobalPodInformer)

	recorder := &backoffRecorder{}
	pod := &v1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "pod", Namespace: "default", UID: types.UID("backoff-test")},
		Status:     v1.PodStatus{Phase: v1.PodRunning},
	}
	return &PortForwardOpts{
		Out:            &fwdpub.Publisher{PublisherName: "test"},
		Config:         config,
		ClientSet:      fake.NewClientset(pod),
		RESTClient:     restClient,
		Context:        "ctx",
		Namespace:      "default",
		Service:        "svc",
		ServiceFwd:     recorder,
		PodName:        "pod",
		PodPort:        "8080",
		LocalIP:        net.ParseIP("127.0.0.1"),
		LocalPort:      strconv.Itoa(localPort),
		HostFile:       hostFile,
		ManualStopChan: make(chan struct{}),
		DoneChan:       make(chan struct{}),
	}, recorder
}

// TestPortForward_KeepsBackoffWhenPortInUse tests that a forward which cannot
// open its local port does not reset the backoff, so its retries slow down.
func TestPortForward_KeepsBackoffWhenPortInUse(t *testing.T) {
	listener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Failed to occupy a port: %v", err)
	}
	defer func() { _ = listener.Close() }()
	addr, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatalf("Unexpected listener address %v", listener.Addr())
	}
	pfo, recorder := newForwardFixture(t, addr.Port)

	if err := pfo.PortForward(); err == nil {
		t.Fatal("Expected an error for a port that is in use")
	}
	// The reset runs in its own goroutine; give a wrong one time to show.
	time.Sleep(50 * time.Millisecond)
	if got := recorder.resets.Load(); got != 0 {
		t.Errorf("Expected no backoff reset, got %d", got)
	}
}

// TestPortForward_ResetsBackoffWhenListening tests that the backoff is reset
// once the local port is open, while the forward is still running.
func TestPortForward_ResetsBackoffWhenListening(t *testing.T) {
	pfo, recorder := newForwardFixture(t, 0)

	result := make(chan error, 1)
	go func() { result <- pfo.PortForward() }()

	deadline := time.Now().Add(5 * time.Second)
	for recorder.resets.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := recorder.resets.Load(); got != 1 {
		t.Errorf("Expected 1 backoff reset, got %d", got)
	}

	pfo.Stop()
	select {
	case err := <-result:
		if err != nil {
			t.Errorf("Expected a clean stop, got: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("PortForward did not return after Stop")
	}
}
