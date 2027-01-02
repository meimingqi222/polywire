module github.com/meimingqi222/polywire

go 1.26.0

require (
	github.com/coder/websocket v1.8.14
	github.com/meimingqi222/polywire/proto v0.0.0
	github.com/tailscale/hujson v0.0.0-20261214173757-8cf2fc3ee7af
	gopkg.in/yaml.v3 v3.0.1
	modernc.org/sqlite v1.64.0
)

require (
	github.com/dustin/go-humanize v1.1.0 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/mattn/go-isatty v0.0.24 // indirect
	github.com/ncruces/go-strftime v1.1.0 // indirect
	github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec // indirect
	golang.org/x/sys v0.49.0 // indirect
	modernc.org/libc v1.80.1 // indirect
	modernc.org/mathutil v1.7.1 // indirect
	modernc.org/memory v1.12.1 // indirect
)

replace github.com/meimingqi222/polywire/proto => ./proto
