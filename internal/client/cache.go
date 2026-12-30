package client

import (
	"crypto/sha256"
	"fmt"
	"os"
	"strings"
	"sync"
)

// The provider's Configure runs once per resource and data source the
// framework serves, each time with the same settings. Without sharing, each
// call would open its own gRPC connection. DialCached keeps one client per
// distinct configuration for the life of the provider process, so every
// resource and data source talks to the cluster over the same connection.

var (
	cacheMu sync.Mutex
	cache   = map[string]Client{}
)

func cacheKey(cfg Config, caPEM []byte) string {
	// The CA file's content is part of the identity, not just its path: a
	// rotated bundle at the same path must dial a fresh client with the new
	// roots, not reuse one holding the old pool.
	caHash := ""
	if len(caPEM) > 0 {
		caHash = fmt.Sprintf("%x", sha256.Sum256(caPEM))
	}
	return fmt.Sprintf("%s\x00%s\x00%s\x00%s\x00%d\x00%d", cfg.Endpoint, cfg.APIKey, cfg.CACertFile, caHash, cfg.WaitTimeout, cfg.CallTimeout)
}

// DialCached returns the client for cfg, opening it the first time that
// configuration is seen and reusing it afterwards.
func DialCached(cfg Config) (Client, error) {
	return dialCached(cfg, os.ReadFile)
}

func dialCached(cfg Config, readFile func(string) ([]byte, error)) (Client, error) {
	var caPEM []byte
	var err error
	if cfg.CACertFile != "" && strings.HasPrefix(strings.TrimSpace(cfg.Endpoint), "https://") {
		caPEM, err = readFile(cfg.CACertFile)
		if err != nil {
			return nil, fmt.Errorf("read ca_cert_file: %w", err)
		}
	}
	key := cacheKey(cfg, caPEM)
	cacheMu.Lock()
	defer cacheMu.Unlock()
	if c, ok := cache[key]; ok {
		return c, nil
	}
	c, err := dial(cfg, caPEM)
	if err != nil {
		return nil, err
	}
	cache[key] = c
	return c, nil
}
