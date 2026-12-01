// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package server

import (
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5/middleware"
)

// problemContentType is the media type for RFC 9457 problem details.
const problemContentType = "application/problem+json"

// Problem is an RFC 9457 "Problem Details for HTTP APIs" error body.
//
// Using the standard format means clients can handle errors from this service
// like errors from any other API, and the format can grow (e.g. a "type" URI per
// error kind) without breaking existing clients.
type Problem struct {
	// Type is a URI identifying the problem type; "about:blank" means the HTTP
	// status code alone describes it.
	Type   string `json:"type"`
	Title  string `json:"title"`
	Status int    `json:"status"`
	Detail string `json:"detail,omitempty"`

	// RequestID is an extension member that lets a client quote the request
	// when reporting an issue, so it can be found in the server logs.
	RequestID string `json:"request_id,omitempty"`
}

// writeProblem writes a problem details response. An empty detail is omitted.
func writeProblem(w http.ResponseWriter, r *http.Request, status int, detail string) {
	body, err := json.Marshal(Problem{
		Type:      "about:blank",
		Title:     http.StatusText(status),
		Status:    status,
		Detail:    detail,
		RequestID: middleware.GetReqID(r.Context()),
	})
	if err != nil {
		// Marshaling a struct of strings and ints can't fail.
		panic(err)
	}

	w.Header().Set("Content-Type", problemContentType)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)

	_, _ = w.Write(append(body, '\n'))
}
