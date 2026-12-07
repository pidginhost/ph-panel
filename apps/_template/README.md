# App Template

This is a template for creating new PH Panel apps. To scaffold a new app:

1. Copy this directory to `apps/<your-app-name>/`
2. Search and replace `APPNAME` with your app name in all files
3. Update `go.mod` module path
4. Update `frontend/package.json` name
5. Add the app to the root `go.work`:
   ```
   use ./apps/<your-app-name>
   ```
6. Add the frontend to `pnpm-workspace.yaml`:
   ```
   - "apps/<your-app-name>/frontend"
   ```
7. Run `pnpm install` from the monorepo root
8. Run `cd apps/<your-app-name> && go mod tidy`

## Structure

- `main.go` - Wails desktop entry point (module root, so it can embed `frontend/dist`)
- `cmd/server/` - Web server entry point
- `internal/api/` - HTTP API (chi router)
- `internal/storage/` - Persistence abstraction (encrypted JSON for desktop, session-backed for web)
- `internal/config/` - Environment configuration
- `frontend/` - React + Vite + TypeScript frontend
- `Taskfile.yml`, `build/` - Wails v3 desktop build tasks and platform assets
- `deploy/` - Dockerfile (build context is monorepo root)
- `chart/` - Helm chart for Kubernetes deployment

## Development

Desktop targets need the Wails v3 CLI on `PATH`:
`go install github.com/wailsapp/wails/v3/cmd/wails3@v3.1.0`.

```bash
# Desktop mode (Wails)
make dev-desktop

# Web mode
make dev-web

# Build desktop binary
make build-desktop

# Build web Docker image
make build-web
```
