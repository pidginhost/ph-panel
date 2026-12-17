package api

// Swagger/OpenAPI annotations for the PH Panel Core API.
// Run `swag init -g internal/api/swagger.go -o docs/swagger --parseDependency --parseInternal`
// from the core/ directory to regenerate.

// @title PH Panel Core API
// @version 1.0
// @description Hosting control panel API with role-based access (owner, reseller, account).

// @host localhost:8080
// @BasePath /api

// @securityDefinitions.apikey BearerAuth
// @in header
// @name Authorization
// @description Enter "Bearer {token}" to authenticate.

// @securityDefinitions.apikey DeployTicket
// @in header
// @name Authorization
// @description Enter "Bearer phsd_..." with the ticket of a static site deploy.

// @tag.name Auth
// @tag.description Authentication endpoints (login, logout, refresh)
// @tag.name Admin
// @tag.description Server owner endpoints (plans, resellers, accounts, stats)
// @tag.name Reseller
// @tag.description Reseller endpoints (account management, app config)
// @tag.name Account
// @tag.description Account user endpoints (domains, email, apps, preferences)
// @tag.name StaticDeploys
// @tag.description Static site upload with a deploy ticket
// @tag.name Apps
// @tag.description App integration callbacks (bootstrap, preferences)
