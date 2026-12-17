package servicev1

import "net/http"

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
		Owner string `json:"owner"`
	}
	if !decode(w, r, &body) {
		return
	}
	if err := h.accounts.Transfer(r.Context(), client(r), ref(r), body.Owner); err != nil {
		problem(w, err)
		return
	}
	h.log(r, "service.transfer")
	respond(w, 200, struct{}{})
}
