package action

import (
	"context"
	"fmt"
)

// weakness describes a setup in which write access is enough to get around
// approvals, as far as the API shows. It is empty if none was found, which
// does not mean that there is none: where the signing key is stored, for one,
// can't be seen from here.
func (h *Handler) weakness(ctx context.Context) string {
	p, err := h.client.DefaultBranchProtection(ctx)
	switch {
	case err != nil:
		return ""
	case p.Unavailable:
		return "this repository is private, and its plan has no protected branches. Anyone with write access can push to " + p.Branch +
			", change the workflows there and use them to read the signing key, so they can forge approvals. See docs/PRIVATE_REPOSITORIES.md for what helps"
	case !p.Protected:
		return fmt.Sprintf("branch %s is not protected: anyone with write access can change the workflows there, and the approval policy if it is in this repository", p.Branch)
	}
	return ""
}
