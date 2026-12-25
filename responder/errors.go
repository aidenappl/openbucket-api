package responder

import (
	"encoding/json"
	"log"
	"net/http"
)

type ErrorResponse struct {
	Error        any    `json:"error"`
	ErrorMessage string `json:"error_message"`
	ErrorCode    int    `json:"error_code"`
}

// failureRecorder is the request middleware's writer (middleware.statusResponseWriter):
// SendError hands it the reason so the request's http.request.end event carries it.
type failureRecorder interface {
	RecordFailure(message string, err error)
}

// recordFailure finds a failureRecorder under any wrapping writers (gzip).
func recordFailure(w http.ResponseWriter, message string, err error) {
	for w != nil {
		if fr, ok := w.(failureRecorder); ok {
			fr.RecordFailure(message, err)
			return
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return
		}
		w = u.Unwrap()
	}
}

func SendError(w http.ResponseWriter, status int, errMessage string, err ...error) {
	var cause error
	if len(err) > 0 {
		cause = err[0]
	}
	recordFailure(w, errMessage, cause)
	if len(err) > 0 && err[0] != nil {
		log.Println(status, " Error response:", errMessage, err[0].Error())
	} else {
		log.Println(status, " Error response:", errMessage)
	}
	errResp := ErrorResponse{
		Error:        nil,
		ErrorMessage: errMessage,
		ErrorCode:    1000,
	}
	// Internal error details are logged above but not exposed to the client.

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if encErr := json.NewEncoder(w).Encode(errResp); encErr != nil {
		log.Printf("failed to encode error response: %v", encErr)
	}
}

func SendErrorWithParams(w http.ResponseWriter, err string, status int, errorCode *int, errorMessage *string) {
	errResp := ErrorResponse{
		Error:        err,
		ErrorMessage: "",
		ErrorCode:    1000,
	}

	if errorCode != nil && *errorCode > 0 {
		errResp.ErrorCode = *errorCode
	}

	if errorMessage != nil && len(*errorMessage) > 0 {
		errResp.ErrorMessage = *errorMessage
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if encErr := json.NewEncoder(w).Encode(errResp); encErr != nil {
		log.Printf("failed to encode error response: %v", encErr)
	}
}

func ErrMissingParam(w http.ResponseWriter, field string) {
	SendError(w, http.StatusBadRequest, "missing required param: "+field)
}

func ErrMissingKey(w http.ResponseWriter, key string) {
	SendError(w, http.StatusBadRequest, "missing required key: "+key)
}
