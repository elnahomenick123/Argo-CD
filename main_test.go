package main

import (
	"errors"
	"sync"
	"testing"
	"time"
)

// MockTokenProvider is a mock implementation of TokenProvider.
type MockTokenProvider struct {
	mu           sync.Mutex
	calls        int
	tokenToValue map[int64]string
	errToReturn  map[int64]error
}

func (m *MockTokenProvider) GenerateToken(installationID int64) (*Token, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	if err, exists := m.errToReturn[installationID]; exists && err != nil {
		return nil, err
	}
	val := "token-default"
	if v, exists := m.tokenToValue[installationID]; exists {
		val = v
	}
	return &Token{
		Value:     val,
		ExpiresAt: time.Now().Add(1 * time.Hour),
	}, nil
}

func TestNoCachingOfFailedGenerations(t *testing.T) {
	provider := &MockTokenProvider{
		errToReturn: map[int64]error{
			1: errors.New("GitHub API Down"),
		},
	}
	manager := NewGitHubAppCredentialManager(provider, 10*time.Millisecond)

	// First attempt should fail
	_, err := manager.GetToken(1)
	if err == nil {
		t.Fatal("expected error, got nil")
	}

	// Wait for backoff to expire
	time.Sleep(15 * time.Millisecond)

	// Change provider to succeed
	provider.mu.Lock()
	provider.errToReturn[1] = nil
	provider.tokenToValue = map[int64]string{1: "valid-token"}
	provider.mu.Unlock()

	// Second attempt should succeed immediately without serving a cached error
	token, err := manager.GetToken(1)
	if err != nil {
		t.Fatalf("expected success, got error: %v", err)
	}
	if token != "valid-token" {
		t.Fatalf("expected 'valid-token', got '%s'", token)
	}
}

func TestProactiveCacheEvictionOnAuthFailure(t *testing.T) {
	provider := &MockTokenProvider{
		tokenToValue: map[int64]string{
			1: "expired-or-invalid-token",
		},
	}
	manager := NewGitHubAppCredentialManager(provider, 1*time.Second)
	gitClient := NewGitClient(manager)

	// Get token initially (will be cached)
	token, err := manager.GetToken(1)
	if err != nil {
		t.Fatalf("failed to get token: %v", err)
	}
	if token != "expired-or-invalid-token" {
		t.Fatalf("unexpected token: %s", token)
	}

	// Simulate git operation failing with 401 Unauthorized
	err = gitClient.RunOperation(1, func(tok string) error {
		if tok == "expired-or-invalid-token" {
			return errors.New("HTTP 401 Unauthorized")
		}
		return nil
	})
	if err == nil || err.Error() != "HTTP 401 Unauthorized" {
		t.Fatalf("expected HTTP 401 Unauthorized error, got: %v", err)
	}

	// The token should have been evicted. Update provider to return a new valid token.
	provider.mu.Lock()
	provider.tokenToValue[1] = "new-valid-token"
	provider.mu.Unlock()

	// Next operation should fetch the new token
	newToken, err := manager.GetToken(1)
	if err != nil {
		t.Fatalf("failed to get new token: %v", err)
	}
	if newToken != "new-valid-token" {
		t.Fatalf("expected 'new-valid-token', got '%s'", newToken)
	}
}

func TestRateLimitProtection(t *testing.T) {
	provider := &MockTokenProvider{
		errToReturn: map[int64]error{
			1: errors.New("GitHub API Down"),
		},
	}
	manager := NewGitHubAppCredentialManager(provider, 100*time.Millisecond)

	// First attempt fails
	_, err := manager.GetToken(1)
	if err == nil {
		t.Fatal("expected error, got nil")
	}

	// Immediate second attempt should hit rate limit backoff and not call provider again
	provider.mu.Lock()
	provider.calls = 0
	provider.mu.Unlock()

	_, err = manager.GetToken(1)
	if err == nil {
		t.Fatal("expected backoff error, got nil")
	}

	provider.mu.Lock()
	calls := provider.calls
	provider.mu.Unlock()

	if calls != 0 {
		t.Fatalf("expected 0 calls to provider during backoff, got %d", calls)
	}

	// Wait for backoff to expire
	time.Sleep(110 * time.Millisecond)

	// Now it should call the provider again
	_, err = manager.GetToken(1)
	if err == nil {
		t.Fatal("expected error from provider, got nil")
	}

	provider.mu.Lock()
	calls = provider.calls
	provider.mu.Unlock()

	if calls != 1 {
		t.Fatalf("expected 1 call to provider after backoff expired, got %d", calls)
	}
}

func TestThreadSafety(t *testing.T) {
	provider := &MockTokenProvider{}
	manager := NewGitHubAppCredentialManager(provider, 1*time.Second)

	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			_, _ = manager.GetToken(int64(id % 5))
			manager.EvictToken(int64(id % 5))
		}(i)
	}
	wg.Wait()
}
