package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/identity"
)

func (server *Server) inspectManagedControl(writer http.ResponseWriter, request *http.Request) {
	writer.Header().Set("Cache-Control", "no-store")
	actor, _, ok := server.cleanupServiceActor(writer, request, false)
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
		Namespace        string               `json:"subject_namespace"`
		Value            string               `json:"subject_value"`
		DisplayName      string               `json:"display_name"`
		Description      string               `json:"description"`
		BindingID        string               `json:"binding_id"`
		AcquisitionID    string               `json:"acquisition_id"`
		ExpectedRevision *int64               `json:"expected_revision"`
		EffectAuthority  chat.EffectAuthority `json:"effect_authority"`
	}
	if err := decodeStrict(request, &body); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	if body.ExpectedRevision == nil || validateDisplayMetadata(body.DisplayName, body.Description) != nil {
		writeError(writer, invalidRequest(errors.New("expected_revision and valid display metadata are required")))
		return
	}
	result, err := server.repository.ClaimManagedControl(request.Context(), actor, chat.ManagedControlClaimRequest{Subject: chat.AgentSubject{Namespace: body.Namespace, Value: body.Value}, DisplayName: body.DisplayName, Description: body.Description, BindingID: body.BindingID, AcquisitionID: body.AcquisitionID, ExpectedRevision: *body.ExpectedRevision, EffectAuthority: body.EffectAuthority})
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, http.StatusOK, result)
}

func (server *Server) releaseManagedControl(writer http.ResponseWriter, request *http.Request) {
	writer.Header().Set("Cache-Control", "no-store")
	actor, _, ok := server.cleanupServiceActor(writer, request, false)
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

type bindingRegistrationDocument struct {
	BindingID   string  `json:"binding_id"`
	Origin      string  `json:"origin"`
	Linked      bool    `json:"linked"`
	MemberID    *string `json:"member_id"`
	MemberEpoch *int64  `json:"member_epoch"`
	Replayed    bool    `json:"replayed"`
}

// registerWorkerBinding records a manager binding before any worker-effect
// launch (mode new) or confirms one before a launch on an existing binding
// (mode confirm). Only the session-manager service may call it.
func (server *Server) registerWorkerBinding(writer http.ResponseWriter, request *http.Request) {
	writer.Header().Set("Cache-Control", "no-store")
	actor, _, ok := server.managedFenceActor(writer, request)
	if !ok {
		return
	}
	var body struct {
		Mode      string `json:"mode"`
		BindingID string `json:"binding_id"`
		Origin    string `json:"origin"`
		CommandID string `json:"command_id"`
		Subject   *struct {
			Namespace string `json:"namespace"`
			Value     string `json:"value"`
		} `json:"subject"`
		MemberID        json.RawMessage      `json:"member_id"`
		EffectAuthority chat.EffectAuthority `json:"effect_authority"`
	}
	if err := decodeStrict(request, &body); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	registration := chat.BindingRegistrationRequest{Mode: body.Mode, BindingID: body.BindingID, Origin: body.Origin, CommandID: body.CommandID, EffectAuthority: body.EffectAuthority}
	if body.Subject != nil {
		registration.Subject = &chat.AgentSubject{Namespace: body.Subject.Namespace, Value: body.Subject.Value}
	}
	switch body.Mode {
	case chat.BindingRegisterNew:
		if body.MemberID != nil {
			writeError(writer, invalidRequest(errors.New("member_id is not accepted by a new registration")))
			return
		}
	case chat.BindingRegisterConfirm:
		var memberID *string
		if body.MemberID == nil || json.Unmarshal(body.MemberID, &memberID) != nil ||
			memberID != nil && identity.Validate(*memberID, "mem") != nil {
			writeError(writer, invalidRequest(errors.New("confirm requires member_id: a member ID or null")))
			return
		}
		if memberID != nil {
			registration.MemberID = *memberID
		}
	}
	result, err := server.repository.RegisterWorkerBinding(request.Context(), actor, registration)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	document := bindingRegistrationDocument{BindingID: result.BindingID, Origin: result.Origin, Linked: result.Linked, Replayed: result.Replayed}
	if result.Linked {
		document.MemberID, document.MemberEpoch = &result.MemberID, &result.MemberEpoch
	}
	writeJSON(writer, http.StatusOK, document)
}

func (server *Server) registerRecoveryAuthority(writer http.ResponseWriter, request *http.Request) {
	writer.Header().Set("Cache-Control", "no-store")
	actor, _, ok := server.managedFenceActor(writer, request)
	if !ok {
		return
	}
	var body chat.RecoveryAuthorityRequest
	if err := decodeStrict(request, &body); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	result, err := server.repository.RegisterRecoveryAuthority(request.Context(), actor, body)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	status := http.StatusCreated
	if result.Replayed {
		status = http.StatusOK
	}
	writeJSON(writer, status, result)
}

func (server *Server) reportRecoveryAuthorityResult(writer http.ResponseWriter, request *http.Request) {
	actor, auth, ok := server.cleanupServiceActor(writer, request, false)
	if !ok {
		return
	}
	commandID, found := strings.CutSuffix(request.PathValue("recovery_action"), ":report-result")
	if !found {
		writeError(writer, mapError(chat.ErrNotFound))
		return
	}
	var body chat.RecoveryAuthorityReportRequest
	if err := decodeStrict(request, &body); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	result, err := server.repository.ReportRecoveryAuthorityResult(request.Context(), actor, commandID, body)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	setExpiryHeader(writer, auth)
	writeJSON(writer, http.StatusOK, result)
}
