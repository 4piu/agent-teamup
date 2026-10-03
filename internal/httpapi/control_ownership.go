package httpapi

import (
	"errors"
	"net/http"

	"github.com/4piu/agent-teamup/internal/chat"
)

func (server *Server) inspectManagedControl(writer http.ResponseWriter, request *http.Request) {
	writer.Header().Set("Cache-Control", "no-store")
	actor, _, ok := server.managedFenceActor(writer, request)
	if !ok {
		return
	}
	var body struct {
		Namespace string `json:"subject_namespace"`
		Value     string `json:"subject_value"`
	}
	if err := decodeStrict(request, &body); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	result, err := server.repository.InspectManagedControl(request.Context(), actor, chat.AgentSubject{Namespace: body.Namespace, Value: body.Value})
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, http.StatusOK, result)
}

func (server *Server) claimManagedControl(writer http.ResponseWriter, request *http.Request) {
	writer.Header().Set("Cache-Control", "no-store")
	actor, _, ok := server.managedFenceActor(writer, request)
	if !ok {
		return
	}
	var body struct {
		Namespace        string `json:"subject_namespace"`
		Value            string `json:"subject_value"`
		DisplayName      string `json:"display_name"`
		Description      string `json:"description"`
		BindingID        string `json:"binding_id"`
		AcquisitionID    string `json:"acquisition_id"`
		ExpectedRevision *int64 `json:"expected_revision"`
	}
	if err := decodeStrict(request, &body); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	if body.ExpectedRevision == nil || validateDisplayMetadata(body.DisplayName, body.Description) != nil {
		writeError(writer, invalidRequest(errors.New("expected_revision and valid display metadata are required")))
		return
	}
	result, err := server.repository.ClaimManagedControl(request.Context(), actor, chat.ManagedControlClaimRequest{Subject: chat.AgentSubject{Namespace: body.Namespace, Value: body.Value}, DisplayName: body.DisplayName, Description: body.Description, BindingID: body.BindingID, AcquisitionID: body.AcquisitionID, ExpectedRevision: *body.ExpectedRevision})
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, http.StatusOK, result)
}

func (server *Server) releaseManagedControl(writer http.ResponseWriter, request *http.Request) {
	writer.Header().Set("Cache-Control", "no-store")
	actor, _, ok := server.managedFenceActor(writer, request)
	if !ok {
		return
	}
	var body struct {
		MemberID           string `json:"member_id"`
		ServiceID          string `json:"service_id"`
		EnablementRevision int64  `json:"enablement_revision"`
		BindingID          string `json:"binding_id"`
		AcquisitionID      string `json:"acquisition_id"`
		Revision           int64  `json:"revision"`
	}
	if err := decodeStrict(request, &body); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	result, err := server.repository.ReleaseManagedControl(request.Context(), actor, chat.ManagedControlReleaseRequest{MemberID: body.MemberID, Owner: chat.ManagedControlOwner{ServiceID: body.ServiceID, EnablementRevision: body.EnablementRevision, BindingID: body.BindingID, AcquisitionID: body.AcquisitionID, Revision: body.Revision}})
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, http.StatusOK, result)
}
