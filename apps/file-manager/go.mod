module github.com/pidginhost/ph-panel/apps/file-manager

go 1.27.0

require (
	github.com/pidginhost/ph-panel/pkg/appsdk v0.0.0
	github.com/go-chi/chi/v5 v5.5.0
	github.com/gonzalop/ftp v1.8.0
	github.com/google/uuid v1.6.0
	github.com/stretchr/testify v1.12.1
	github.com/studio-b12/gowebdav v0.13.0
	github.com/wailsapp/wails/v3 v3.1.0
	github.com/zalando/go-keyring v0.2.8
)

require (
	github.com/coder/websocket v1.8.14 // indirect
	github.com/danieljoos/wincred v1.2.3 // indirect
	github.com/ebitengine/purego v0.11.1 // indirect
	github.com/go-ole/go-ole v1.3.0 // indirect
	github.com/godbus/dbus/v5 v5.2.4 // indirect
	github.com/golang-jwt/jwt/v5 v5.3.1 // indirect
	go.yaml.in/yaml/v3 v3.0.6 // indirect
	golang.org/x/net v0.63.0 // indirect
	golang.org/x/sys v0.50.0 // indirect
	golang.org/x/term v0.48.0 // indirect
)

replace github.com/pidginhost/ph-panel/pkg/appsdk => ../../pkg/appsdk
