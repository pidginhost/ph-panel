package servicev1

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestPrivateCustomerContact(t *testing.T) {
	f := newProviderFixture(t, true)
	path := "/accounts/first"
	prefix := `{"owner":"user1","limits":{"sites":1,"disk_mb":100,"bandwidth_mb":1000},"contact":`
	for _, invalid := range []string{`{"email":"Bad <bad@example.test>"}`, `{"first_name":"test"}`, `{"email":"bad@example.test","last_name":"test\nname"}`, `{"email":"bad@example.test","first_name":"` + strings.Repeat("a", 101) + `"}`} {
		w := f.call(t, "PUT", path, prefix+invalid+"}", 422)
		require.NotContains(t, w.Body.String(), "bad@example.test")
	}
	body := prefix + `{"email":"ana@example.test","first_name":" Ana ","last_name":"Șerban"}}`
	w := f.call(t, "PUT", path, body, 202)
	require.NotContains(t, w.Body.String(), "ana@example.test")
	f.call(t, "PUT", "/accounts/second", body, 202)
	id := f.ensure(t, "first", "user1", 1)
	var login string
	require.NoError(t, f.db.QueryRow("SELECT email FROM users JOIN accounts ON users.id=accounts.user_id WHERE accounts.id=$1", id).Scan(&login))
	require.True(t, strings.HasSuffix(login, "@service.invalid"))
	read := func() string {
		contacts, err := repo.NewAccountRepo(f.db).Contacts(t.Context(), []uuid.UUID{id})
		require.NoError(t, err)
		c := contacts[id]
		if c == nil {
			return ""
		}
		return strings.TrimSpace(c.FirstName + " " + c.LastName + " " + c.Email)
	}
	require.Equal(t, "Ana Șerban ana@example.test", read())
	f.call(t, "PUT", path, strings.Replace(body, "user1", "other", 1), 409)
	require.NotContains(t, f.call(t, "GET", path, "", 200).Body.String(), "ana@example.test")
	f.call(t, "POST", path+"/transfer", `{"owner":"user2","contact":{"email":"new@example.test"}}`, 200)
	require.Equal(t, "new@example.test", read())
	f.call(t, "POST", path+"/transfer", `{"owner":"user3"}`, 200)
	require.Empty(t, read())
}
