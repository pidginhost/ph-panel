package account

import "github.com/pidginhost/ph-panel/core/internal/repo"

// UseUserReader lets installer tests simulate a user removed after account lookup.
func (h *Handler) UseUserReader(db repo.DBTX) { h.users = repo.NewUserRepo(db) }

// UseSubdomainReader lets uninstall tests simulate a subdomain that cannot be read.
func (h *Handler) UseSubdomainReader(db repo.DBTX) { h.subdomains = repo.NewSubdomainRepo(db) }

// UseDatabaseReader lets uninstall tests simulate database records that cannot be read.
func (h *Handler) UseDatabaseReader(db repo.DBTX) { h.databases = repo.NewDatabaseRepo(db) }
