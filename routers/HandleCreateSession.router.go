package routers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/aidenappl/openbucket-api/aws"
	"github.com/aidenappl/openbucket-api/netguard"

	"github.com/aidenappl/openbucket-api/db"
	"github.com/aidenappl/openbucket-api/middleware"
	"github.com/aidenappl/openbucket-api/query"
	"github.com/aidenappl/openbucket-api/responder"
	"github.com/aidenappl/openbucket-api/tools"
)

type CreateSessionRequest struct {
	BucketName string  `json:"bucket"`
	Nickname   string  `json:"nickname"`
	Region     string  `json:"region"`
	Endpoint   string  `json:"endpoint"`
	AccessKey  *string `json:"access_key_id"`
	SecretKey  *string `json:"secret_access_key"`
}

// validateSessionEndpoint decides whether a user may create a session on
// endpoint. Non-admins may only use the endpoint of an active registered
// instance (admin-managed); admins may use any http(s) endpoint. Either way the
// endpoint must not be, or resolve to, a private, loopback or link-local
// address unless allowlisted (netguard.CheckURL). Storage dials are checked
// again at connect time, so this is the early, user-facing refusal.
func validateSessionEndpoint(ctx context.Context, res netguard.Resolver, endpoint string, isAdmin bool, registered []string) error {
	if !isAdmin {
		want := aws.NormalizeEndpoint(endpoint)
		ok := false
		for _, e := range registered {
			if aws.NormalizeEndpoint(e) == want {
				ok = true
				break
			}
		}
		if !ok {
			return fmt.Errorf("endpoint must be one of the registered storage instances; ask an admin to register it")
		}
		// Registered endpoints were stored scheme-less by older clients; check
		// the form the SDK will use.
		endpoint = want
	}
	return netguard.CheckURL(ctx, res, endpoint)
}

func HandleCreateSession(w http.ResponseWriter, r *http.Request) {
	userID, ok := middleware.GetUserID(r.Context())
	if !ok {
		responder.SendError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}

	var body CreateSessionRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		responder.SendError(w, http.StatusBadRequest, "Invalid request body", err)
		return
	}

	if body.BucketName == "" || body.Region == "" || body.Endpoint == "" {
		responder.SendError(w, http.StatusBadRequest, "Missing required fields")
		return
	}

	// SSRF guard (APL-250): every role — viewer included — may create a
	// session, and the API then calls its endpoint from inside the LAN.
	user, _ := middleware.GetUserFromContext(r.Context())
	isAdmin := user != nil && user.Role == "admin"
	var registered []string
	if !isAdmin {
		active := true
		instances, err := query.ListInstances(db.DB, query.ListInstancesRequest{Active: &active, Limit: db.MAX_LIMIT})
		if err != nil {
			responder.SendError(w, http.StatusInternalServerError, "Failed to load storage instances", err)
			return
		}
		for _, inst := range instances {
			registered = append(registered, inst.Endpoint)
		}
	}
	if err := validateSessionEndpoint(r.Context(), nil, body.Endpoint, isAdmin, registered); err != nil {
		responder.SendError(w, http.StatusBadRequest, err.Error())
		return
	}

	req := query.InsertSessionRequest{
		UserID:     int64(userID),
		BucketName: body.BucketName,
		Nickname:   body.Nickname,
		Region:     body.Region,
		Endpoint:   body.Endpoint,
	}

	if body.AccessKey != nil {
		enc, err := tools.Encrypt(*body.AccessKey)
		if err != nil {
			responder.SendError(w, http.StatusInternalServerError, "Encryption failed", err)
			return
		}
		req.AccessKey = &enc
	}

	if body.SecretKey != nil {
		enc, err := tools.Encrypt(*body.SecretKey)
		if err != nil {
			responder.SendError(w, http.StatusInternalServerError, "Encryption failed", err)
			return
		}
		req.SecretKey = &enc
	}

	id, err := query.InsertSession(db.DB, req)
	if err != nil {
		responder.SendError(w, http.StatusInternalServerError, "Failed to create session", err)
		return
	}

	sess, err := query.GetSessionByID(db.DB, id)
	if err != nil {
		responder.SendError(w, http.StatusInternalServerError, "Failed to retrieve session", err)
		return
	}

	responder.New(w, sess.ToPublic(), "successfully created session")
}
