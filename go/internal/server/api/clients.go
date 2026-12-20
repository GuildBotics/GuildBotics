package api

import (
	"net/http"

	"guildbotics/go/internal/server/ops/clientrelease"
)

func (a *API) clientManifest(w http.ResponseWriter, r *http.Request) {
	ClientRelease(w, r, a.data, r.PathValue("target"), false, nil)
}

func (a *API) clientBinary(w http.ResponseWriter, r *http.Request) {
	ClientRelease(w, r, a.data, r.PathValue("target"), true, nil)
}

// ClientRelease answers this build's client for target from the release
// under data, in the language r asks for: the manifest, or with binary the
// executable. A runner reaches it through the code host's runner API.
func ClientRelease(w http.ResponseWriter, r *http.Request, data, target string, binary bool, vault clientrelease.Vault) {
	clientrelease.Serve(w, data, target, binary, language(r), r.URL.Query().Get("nonce"), vault)
}
