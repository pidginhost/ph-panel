package servicev1

import (
	"net/http"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// Nodes lists current and retired addresses of eligible static nodes.
func (h *Handler) Nodes(w http.ResponseWriter, r *http.Request) {
	out, err := h.accounts.Nodes(r.Context(), client(r))
	if err != nil {
		problem(w, err)
		return
	}
	respond(w, 200, out)
}

// Transfer changes the customer's identifier and revokes existing access.
func (h *Handler) Transfer(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Contact *models.AccountContact `json:"contact"`
		Owner   string                 `json:"owner"`
	}
	if !decode(w, r, &body) {
		return
	}
	if err := h.accounts.TransferContact(r.Context(), client(r), ref(r), body.Owner, body.Contact); err != nil {
		problem(w, err)
		return
	}
	h.log(r, "service.transfer")
	respond(w, 200, struct{}{})
}
