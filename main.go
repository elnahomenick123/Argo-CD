package main

import (
	"errors"
	"fmt"
	"sync"
	"time"
)

// Token represents a GitHub App Installation Access Token.
type Token struct {
	Value     string
	ExpiresAt time.Time
}

// TokenProvider defines the interface for generating installation tokens.
type TokenProvider interface {
	GenerateToken(installationID int64) (*Token, error)
}

// GitHubAppCredentialManager manages the caching and lifecycle of installation tokens.
type GitHubAppCredentialManager struct {
	provider        TokenProvider
	backoffDuration time.Duration

	mu            sync.RWMutex
	cache         map[int64]*Token
	lastFailures  map[int64]time.Time
	failureErrors map[int64]error
}

// NewGitHubAppCredentialManager creates a new manager.
func NewGitHubAppCredentialManager(provider TokenProvider, backoffDuration time.Duration) *GitHubAppCredentialManager {
	return &GitHubAppCredentialManager{
		provider:        provider,
		backoffDuration: backoffDuration,
		cache:           make(map[int64]*Token),
		lastFailures:    make(map[int64]time.Time),
		failureErrors:   make(map[int64]error),
	}
}

// GetToken retrieves a cached token or generates a new one if expired/missing.
// It respects the backoff duration for failed generation attempts.
func (m *GitHubAppCredentialManager) GetToken(installationID int64) (string, error) {
	m.mu.RLock()
	// 1. Check if we have a valid cached token
	if token, exists := m.cache[installationID]; exists {
		if time.Now().Before(token.ExpiresAt) {
			m.mu.RUnlock()
			return token.Value, nil
		}
	}

	// 2. Check if we are in a backoff period after a recent failure
	if lastFailure, exists := m.lastFailures[installationID]; exists {
		if time.Since(lastFailure) < m.backoffDuration {
			err := m.failureErrors[installationID]
			m.mu.RUnlock()
			return "", fmt.Errorf("rate limit protection: backoff active after failure: %w", err)
		}
	}
	m.mu.RUnlock()

	// Acquire write lock to generate token
	m.mu.Lock()
	defer m.mu.Unlock()

	// Double-check cache and backoff under write lock
	if token, exists := m.cache[installationID]; exists {
		if time.Now().Before(token.ExpiresAt) {
			return token.Value, nil
		}
	}
	if lastFailure, exists := m.lastFailures[installationID]; exists {
		if time.Since(lastFailure) < m.backoffDuration {
			err := m.failureErrors[installationID]
			return "", fmt.Errorf("rate limit protection: backoff active after failure: %w", err)
		}
	}

	// Generate new token
	token, err := m.provider.GenerateToken(installationID)
	if err != nil {
		// Record failure for backoff, do NOT cache the token
		m.lastFailures[installationID] = time.Now()
		m.failureErrors[installationID] = err
		return "", err
	}

	// Success: cache the token and clear any previous failure state
	m.cache[installationID] = token
	delete(m.lastFailures, installationID)
	delete(m.failureErrors, installationID)

	return token.Value, nil
}

// EvictToken removes a token from the cache immediately (e.g., on auth failure).
func (m *GitHubAppCredentialManager) EvictToken(installationID int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.cache, installationID)
}

// GitClient simulates git operations.
type GitClient struct {
	manager *GitHubAppCredentialManager
}

// NewGitClient creates a new GitClient.
func NewGitClient(manager *GitHubAppCredentialManager) *GitClient {
	return &GitClient{manager: manager}
}

// RunOperation simulates a git operation using the token.
// If the operation returns an authentication error (401/403), the token is evicted.
func (c *GitClient) RunOperation(installationID int64, opFunc func(token string) error) error {
	token, err := c.manager.GetToken(installationID)
	if err != nil {
		return fmt.Errorf("failed to get token: %w", err)
	}

	err = opFunc(token)
	if err != nil {
		// Check if it's an authentication error (401/403)
		if isAuthError(err) {
			// Evict the token immediately
			c.manager.EvictToken(installationID)
		}
		return err
	}

	return nil
}

func isAuthError(err error) bool {
	if err == nil {
		return false
	}
	return err.Error() == "HTTP 401 Unauthorized" || err.Error() == "HTTP 403 Forbidden"
}

func main() {
	fmt.Println("Argo CD Repo Server GitHub App Token Cache Manager initialized.")
}
