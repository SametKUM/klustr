package kube

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	clienttesting "k8s.io/client-go/testing"
	metricsv1beta1 "k8s.io/metrics/pkg/apis/metrics/v1beta1"
	metricsfake "k8s.io/metrics/pkg/client/clientset/versioned/fake"
)

func TestClusterPodMetricsSharesOverlappingMisses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cs := metricsfake.NewSimpleClientset()
		m := &ClientManager{metrics: newMetricsCache()}
		var calls atomic.Int32
		release := make(chan struct{})
		cs.PrependReactor("list", "pods", func(clienttesting.Action) (bool, runtime.Object, error) {
			calls.Add(1)
			<-release
			return true, &metricsv1beta1.PodMetricsList{}, nil
		})
		results := make(chan error, 8)
		for range 8 {
			go func() {
				_, err := m.clusterPodMetrics(t.Context(), cs, "one")
				results <- err
			}()
		}
		synctest.Wait()
		close(release)
		for range 8 {
			if err := <-results; err != nil {
				t.Fatal(err)
			}
		}
		if _, err := m.clusterPodMetrics(t.Context(), cs, "one"); err != nil || calls.Load() != 1 {
			t.Fatalf("overlapping reads and cache hit: calls=%d err=%v", calls.Load(), err)
		}
		time.Sleep(podMetricsTTL)
		if _, err := m.clusterPodMetrics(t.Context(), cs, "one"); err != nil || calls.Load() != 2 {
			t.Fatalf("expired snapshot: calls=%d err=%v", calls.Load(), err)
		}
	})
}

func TestCachedListCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mc := newMetricsCache()
		reader, stopReader := context.WithCancel(t.Context())
		waiter, stopWaiter := context.WithCancel(t.Context())
		defer stopReader()
		defer stopWaiter()
		var calls atomic.Int32
		read := func(ctx context.Context) error {
			_, err := readCachedList(ctx, mc, mc.warnEvents, "one", 50, warningEventsTTL, func() ([]EventInfo, error) {
				if calls.Add(1) == 1 {
					<-ctx.Done()
					return nil, ctx.Err()
				}
				return []EventInfo{}, nil
			})
			return err
		}
		first, second, third := make(chan error, 1), make(chan error, 1), make(chan error, 1)
		go func() { first <- read(reader) }()
		synctest.Wait()
		go func() { second <- read(waiter) }()
		go func() { third <- read(t.Context()) }()
		synctest.Wait()
		stopWaiter()
		if err := <-second; !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled waiter: %v", err)
		}
		stopReader()
		if err := <-first; !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled reader: %v", err)
		}
		if err := <-third; err != nil || calls.Load() != 2 {
			t.Fatalf("remaining waiter: calls=%d err=%v", calls.Load(), err)
		}
	})
}

func TestCachedListReleasesWaitersAfterPanic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mc := newMetricsCache()
		release := make(chan struct{})
		panicked := make(chan any, 1)
		go func() {
			defer func() { panicked <- recover() }()
			_, _ = readCachedList(t.Context(), mc, mc.warnEvents, "one", 50, warningEventsTTL, func() ([]EventInfo, error) {
				<-release
				panic("reader failed")
			})
		}()
		synctest.Wait()

		load := func() ([]EventInfo, error) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			return readCachedList(ctx, mc, mc.warnEvents, "one", 50, warningEventsTTL, func() ([]EventInfo, error) {
				return []EventInfo{{Name: "fresh"}}, nil
			})
		}
		waiter := make(chan error, 1)
		go func() {
			_, err := load()
			waiter <- err
		}()
		synctest.Wait()
		close(release)

		if got := <-panicked; got != "reader failed" {
			t.Errorf("reader panic = %v, want original panic", got)
		}
		if err := <-waiter; !errors.Is(err, errListReadAborted) {
			t.Errorf("waiter got %v, want %v", err, errListReadAborted)
		}
		if list, err := load(); err != nil || len(list) != 1 || list[0].Name != "fresh" {
			t.Fatalf("read after panic: list=%v err=%v", list, err)
		}
	})
}

func TestCachedListIsolatesKeysAndInvalidation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mc := newMetricsCache()
		release := make(chan struct{})
		done := make(chan error, 1)
		go func() {
			_, err := readCachedList(t.Context(), mc, mc.warnEvents, "one", 50, warningEventsTTL, func() ([]EventInfo, error) {
				<-release
				return []EventInfo{{Name: "old"}}, nil
			})
			done <- err
		}()
		synctest.Wait()
		calls := 0
		check := func(ctx string, limit int) {
			t.Helper()
			list, err := readCachedList(t.Context(), mc, mc.warnEvents, ctx, limit, warningEventsTTL, func() ([]EventInfo, error) {
				calls++
				return []EventInfo{{Name: "fresh"}}, nil
			})
			if err != nil || len(list) != 1 || list[0].Name != "fresh" {
				t.Fatalf("unexpected list %+v, err=%v", list, err)
			}
		}
		check("two", 50)
		check("one", 25)
		mc.invalidate("one")
		check("one", 50)
		close(release)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		check("one", 50)
		check("two", 50)
		if calls != 3 {
			t.Fatalf("got %d fresh loads, want 3", calls)
		}
	})
}
