package cache

import icache "github.com/lusd2904/smart-finance-platform/services/market-read/internal/cache"

type Cache = icache.Cache

var (
	New           = icache.New
	NewWithClient = icache.NewWithClient
)
