package serverless

import (
	"context"
	"errors"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type configTestStore struct {
	load func(context.Context) (Config, error)
	save func(context.Context, Config) error
}

func (s configTestStore) Load(ctx context.Context) (Config, error) {
	return s.load(ctx)
}

func (s configTestStore) Save(ctx context.Context, cfg Config) error {
	return s.save(ctx, cfg)
}

func TestCanceledRouteDoesNotPoisonFollowingRequests(t *testing.T) {
	var loads atomic.Int32
	m, err := New(Runtime{}, nil, configTestStore{
		load: func(ctx context.Context) (Config, error) {
			loads.Add(1)
			return Config{}, ctx.Err()
		},
	})
	require.NoError(t, err)
	t.Cleanup(m.Stop)
	router := ingressRouter(m, 1, "203.0.113.1")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest("POST", "/v1/responses", nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, 499, rec.Code)
	require.Empty(t, rec.Body.String())
	for i := 0; i < 4; i++ {
		response := request(t, router, "/v1/responses")
		require.Equal(t, 200, response.Code, response.Body.String())
		require.Equal(t, "primary", response.Body.String())
	}
	require.Equal(t, int32(1), loads.Load())
}

func TestConfigRefreshSurvivesCanceledInitiator(t *testing.T) {
	entered, release := make(chan context.Context, 1), make(chan struct{})
	var once sync.Once
	finish := func() { once.Do(func() { close(release) }) }
	defer finish()
	var loads atomic.Int32
	m, err := New(Runtime{}, nil, configTestStore{
		load: func(ctx context.Context) (Config, error) {
			loads.Add(1)
			entered <- ctx
			select {
			case <-release:
				return Config{AffinityScope: AffinityKeyIP}, nil
			case <-ctx.Done():
				return Config{}, ctx.Err()
			}
		},
	})
	require.NoError(t, err)
	t.Cleanup(m.Stop)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first := make(chan error, 1)
	go func() { _, err := m.Config(ctx); first <- err }()
	var shared context.Context
	select {
	case shared = <-entered:
	case <-time.After(time.Second):
		t.Fatal("configuration load did not start")
	}
	cancel()
	select {
	case err := <-first:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(time.Second):
		t.Fatal("canceled caller waited for the shared load")
	}
	require.NoError(t, shared.Err(), "a request cancellation must not cancel the shared read")
	deadline, bounded := shared.Deadline()
	require.True(t, bounded)
	require.WithinDuration(t, time.Now(), deadline, 3*time.Second)

	finish()
	cfg, err := m.Config(context.Background())
	require.NoError(t, err)
	require.Equal(t, AffinityKeyIP, cfg.AffinityScope)
	require.Equal(t, int32(1), loads.Load())
}

func TestConfigCanceledWaiterDoesNotWaitForStore(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	finish := func() { once.Do(func() { close(release) }) }
	defer finish()
	m, err := New(Runtime{}, nil, configTestStore{
		load: func(ctx context.Context) (Config, error) {
			close(entered)
			select {
			case <-release:
				return Config{}, nil
			case <-ctx.Done():
				return Config{}, ctx.Err()
			}
		},
	})
	require.NoError(t, err)
	t.Cleanup(m.Stop)
	first := make(chan error, 1)
	go func() { _, err := m.Config(context.Background()); first <- err }()
	<-entered

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := m.Config(ctx); done <- err }()
	cancel()
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(time.Second):
		t.Fatal("canceled waiter remained blocked behind the configuration read")
	}
	finish()
	require.NoError(t, <-first)
}

func TestConfigFailureDoesNotOutliveStoreRecovery(t *testing.T) {
	for _, tc := range []struct {
		name   string
		config Config
		err    error
	}{
		{name: "storage_error", err: errors.New("storage temporarily unavailable")},
		{name: "timeout", err: context.DeadlineExceeded},
		{name: "invalid_config", config: Config{AffinityScope: "invalid"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var loads atomic.Int32
			m, err := New(Runtime{}, nil, configTestStore{
				load: func(context.Context) (Config, error) {
					if loads.Add(1) == 1 {
						return tc.config, tc.err
					}
					return Config{}, nil
				},
			})
			require.NoError(t, err)
			t.Cleanup(m.Stop)
			router := ingressRouter(m, 1, "203.0.113.1")
			require.Equal(t, 503, request(t, router, "/v1/responses").Code)
			recovered := request(t, router, "/v1/responses")
			require.Equal(t, 200, recovered.Code, recovered.Body.String())
			require.Equal(t, int32(2), loads.Load())
		})
	}
}

func TestConfigSaveInvalidatesInFlightRefresh(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	finish := func() { releaseOnce.Do(func() { close(release) }) }
	defer finish()
	var mu sync.Mutex
	current := Config{AffinityScope: AffinityAPIKey}
	var loads atomic.Int32
	m, err := New(Runtime{}, nil, configTestStore{
		load: func(ctx context.Context) (Config, error) {
			mu.Lock()
			snapshot := current
			mu.Unlock()
			if loads.Add(1) == 1 {
				close(entered)
				select {
				case <-release:
				case <-ctx.Done():
					return Config{}, ctx.Err()
				}
			}
			return snapshot, nil
		},
		save: func(_ context.Context, cfg Config) error {
			mu.Lock()
			current = cfg
			mu.Unlock()
			return nil
		},
	})
	require.NoError(t, err)
	t.Cleanup(m.Stop)
	first := make(chan error, 1)
	go func() { _, err := m.Config(context.Background()); first <- err }()
	<-entered

	updated := Config{AffinityScope: AffinityKeyIP}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	require.NoError(t, m.Save(ctx, updated))
	got, err := m.Config(ctx)
	require.NoError(t, err)
	require.Equal(t, updated, got)

	finish()
	require.NoError(t, <-first)
	got, err = m.Config(context.Background())
	require.NoError(t, err)
	require.Equal(t, updated, got, "an old read cannot undo a completed Save")
}

func TestConfigConcurrentRequestsShareRefresh(t *testing.T) {
	var loads atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	finish := func() { releaseOnce.Do(func() { close(release) }) }
	defer finish()
	m, err := New(Runtime{}, nil, configTestStore{
		load: func(ctx context.Context) (Config, error) {
			if loads.Add(1) == 1 {
				close(entered)
			}
			select {
			case <-release:
				return Config{}, nil
			case <-ctx.Done():
				return Config{}, ctx.Err()
			}
		},
	})
	require.NoError(t, err)
	t.Cleanup(m.Stop)
	const callers = 24
	results := make(chan error, callers)
	for i := 0; i < callers; i++ {
		go func() { _, err := m.Config(context.Background()); results <- err }()
	}
	<-entered
	finish()
	for i := 0; i < callers; i++ {
		require.NoError(t, <-results)
	}
	require.Equal(t, int32(1), loads.Load())
}
