module github.com/pidginhost/phpanel/apps/APPNAME

go 1.27.0

require (
	github.com/pidginhost/phpanel/pkg/appsdk v0.0.0
	github.com/wailsapp/wails/v3 v3.1.0
)

replace github.com/pidginhost/phpanel/pkg/appsdk => ../../pkg/appsdk
