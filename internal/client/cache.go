package client

import (
	"fmt"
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

func cacheKey(cfg Config) string {
	return fmt.Sprintf("%s\x00%s\x00%s\x00%d", cfg.Endpoint, cfg.APIKey, cfg.CACertFile, cfg.WaitTimeout)
}

// DialCached returns the client for cfg, opening it the first time that
// configuration is seen and reusing it afterwards.
func DialCached(cfg Config) (Client, error) {
	key := cacheKey(cfg)
	cacheMu.Lock()
	defer cacheMu.Unlock()
	if c, ok := cache[key]; ok {
		return c, nil
	}
	c, err := Dial(cfg)
	if err != nil {
		return nil, err
	}
	cache[key] = c
	return c, nil
}
