module github.com/lusd2904/smart-finance-platform/services/market-read

go 1.26.0

require (
	github.com/go-sql-driver/mysql v1.8.1
	github.com/golang-jwt/jwt/v5 v5.2.2
	github.com/gorilla/websocket v1.5.4-0.20240701034025-d67f41855da4
	github.com/lusd2904/smart-finance-platform/services/klineread v0.0.0
	github.com/lusd2904/smart-finance-platform/services/sfpshared v0.0.0
	github.com/redis/go-redis/v9 v9.7.3
	golang.org/x/text v0.44.0
)

replace github.com/lusd2904/smart-finance-platform/services/klineread => ../klineread

replace github.com/lusd2904/smart-finance-platform/services/sfpshared => ../sfpshared

require (
	filippo.io/edwards25519 v1.1.0 // indirect
	github.com/cespare/xxhash/v2 v2.2.0 // indirect
	github.com/dgryski/go-rendezvous v0.0.0-20200823014737-9f7001d12a5f // indirect
	golang.org/x/net v0.64.0 // indirect
)
