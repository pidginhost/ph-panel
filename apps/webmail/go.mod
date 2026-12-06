module github.com/pidginhost/phpanel/apps/webmail

go 1.27.0

require (
	github.com/ProtonMail/go-crypto v1.5.2
	github.com/SherClockHolmes/webpush-go v1.4.0
	github.com/digitorus/pkcs7 v0.0.0-20261104125046-a476de3098e4
	github.com/emersion/go-ical v0.0.0-20261112170022-46c5b53a1723
	github.com/emersion/go-imap/v2 v2.0.0-beta.9
	github.com/emersion/go-message v0.18.2
	github.com/emersion/go-vcard v0.1.0
	github.com/emersion/go-webdav v0.8.0
	github.com/go-chi/chi/v5 v5.5.0
	github.com/google/uuid v1.6.0
	github.com/hashicorp/golang-lru/v2 v2.0.7
	github.com/jackc/pgx/v5 v5.13.0
	github.com/pidginhost/phpanel-server-agent v0.0.0-00010101000000-000000000000
	github.com/pidginhost/phpanel/pkg/agentclient v0.0.0-00010101000000-000000000000
	github.com/pidginhost/phpanel/pkg/metrics v0.0.0
	github.com/prometheus/client_golang v1.25.0
	github.com/stretchr/testify v1.12.1
	github.com/teambition/rrule-go v1.8.2
	golang.org/x/crypto v0.59.0
	google.golang.org/grpc v1.85.0
	google.golang.org/protobuf v1.36.12
	software.sslmate.com/src/go-pkcs12 v0.7.4
)

require (
	github.com/beorn7/perks v1.0.1 // indirect
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/cloudflare/circl v1.6.5 // indirect
	github.com/emersion/go-sasl v0.0.0-20241020182733-b788ff22d5a6 // indirect
	github.com/golang-jwt/jwt/v5 v5.3.1 // indirect
	github.com/jackc/pgpassfile v1.0.0 // indirect
	github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761 // indirect
	github.com/jackc/puddle/v2 v2.2.3 // indirect
	github.com/munnerz/goautoneg v0.0.0-20191010083416-a7dc8b61c822 // indirect
	github.com/pandatix/go-abnf v0.5.5 // indirect
	github.com/prometheus/client_model v0.6.3 // indirect
	github.com/prometheus/common v0.73.1 // indirect
	github.com/prometheus/procfs v0.23.0 // indirect
	go.yaml.in/yaml/v3 v3.0.6 // indirect
	golang.org/x/net v0.63.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.50.0 // indirect
	golang.org/x/text v0.44.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20261110000943-09e21b237f2c // indirect
)

replace github.com/pidginhost/phpanel/pkg/agentclient => ../../pkg/agentclient

replace github.com/pidginhost/phpanel/pkg/metrics => ../../pkg/metrics

replace github.com/pidginhost/phpanel-server-agent => ../../../phpanel-server-agent
