package manager

import (
	"errors"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

// reservationConfirmation always carries the original recorded link. It must
// not resolve a subject again or silently adopt a modern reservation as legacy.
func reservationConfirmation(r store.BindingReservation) (teamup.BindingRegistration, error) {
	if r.BindingID == "" || r.State != "registered" ||
		(r.Operation != "worker.spawn" && r.Operation != "worker.enroll") ||
		(r.RegisteredMemberID == "") != (r.RegisteredMemberEpoch == 0) || r.RegisteredMemberEpoch < 0 ||
		(r.Operation == "worker.spawn" && r.RegisteredMemberID != "") {
		return teamup.BindingRegistration{}, errors.New("reservation has no valid recorded registration")
	}
	request := teamup.BindingRegistration{Mode: "confirm", BindingID: r.BindingID, ExpectedOrigin: "spawn"}
	if r.Operation == "worker.enroll" {
		request.ExpectedOrigin = "enroll"
	}
	if r.RegisteredMemberID != "" {
		member, epoch := r.RegisteredMemberID, r.RegisteredMemberEpoch
		request.MemberID, request.ExpectedMemberEpoch = &member, &epoch
	}
	return request, nil
}
