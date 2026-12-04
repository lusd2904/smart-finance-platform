module github.com/lusd2904/smart-finance-platform/services/sfp-intel

go 1.26.0

require (
	github.com/go-sql-driver/mysql v1.8.1
	github.com/golang-jwt/jwt/v5 v5.2.2
	github.com/google/uuid v1.6.0
	github.com/lusd2904/smart-finance-platform/services/sfpshared v0.0.0
	github.com/redis/go-redis/v9 v9.7.3
	golang.org/x/crypto v0.35.0
	golang.org/x/sync v0.25.0
)

require (
	filippo.io/edwards25519 v1.1.0 // indirect
	github.com/cespare/xxhash/v2 v2.2.0 // indirect
	github.com/dgryski/go-rendezvous v0.0.0-20200823014737-9f7001d12a5f // indirect
)

replace github.com/lusd2904/smart-finance-platform/services/sfpshared => ../sfpshared
