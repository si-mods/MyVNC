module github.com/si-mods/MyVNC

go 1.27.3

tool github.com/egoist/mygo/cmd/mygo

require (
	github.com/ebitengine/purego v0.11.1
	github.com/egoist/mygo v1.0.0-beta.13
	github.com/kubai087/kubai-icons/packages/mygo v0.36.0
	github.com/modelcontextprotocol/go-sdk v1.8.0
	golang.org/x/sys v0.50.0
)

require (
	github.com/ProtonMail/go-crypto v1.4.1 // indirect
	github.com/cloudflare/circl v1.6.2 // indirect
	github.com/go-text/typesetting v0.3.5 // indirect
	github.com/google/jsonschema-go v0.4.3 // indirect
	github.com/klauspost/compress v1.18.6 // indirect
	github.com/segmentio/asm v1.1.3 // indirect
	github.com/segmentio/encoding v0.5.4 // indirect
	github.com/ulikunitz/xz v0.5.15 // indirect
	github.com/yosida95/uritemplate/v3 v3.0.2 // indirect
	go.digitalxero.dev/rpm v0.3.4 // indirect
	golang.org/x/crypto v0.57.0 // indirect
	golang.org/x/image v0.47.0 // indirect
	golang.org/x/net v0.59.0 // indirect
	golang.org/x/oauth2 v0.35.0 // indirect
	golang.org/x/sync v0.24.0 // indirect
	golang.org/x/text v0.43.0 // indirect
	golang.org/x/time v0.15.0 // indirect
)

replace github.com/egoist/mygo => github.com/si-mods/mygo v0.10.2-0.20261228125346-c863088418cf

// The module for MyGo 1.0, until https://github.com/kubai087/kubai-icons/pull/255 is released.
replace github.com/kubai087/kubai-icons/packages/mygo => github.com/sunny0826/kubai-icons/packages/mygo v0.28.1-0.20261217102912-3b0616686650
