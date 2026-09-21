package discord

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

func validOpenRequest() OpenRequest {
	return OpenRequest{Token: "secret", GuildID: "1", ChannelID: "2", OwnerUserID: "3", Intents: GatewayIntentsNone}
}

func validIdentity() Identity {
	return Identity{ApplicationID: "4", GuildID: "1", ChannelID: "2", OwnerUserID: "3", Intents: GatewayIntentsNone, CanViewChannel: true, CanSendMessages: true}
}

func TestValidateIdentityExactProfile(t *testing.T) {
	request := validOpenRequest()
	if err := ValidateIdentity(validIdentity(), request); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*Identity){
		func(v *Identity) { v.ApplicationID = "" }, func(v *Identity) { v.GuildID = "9" },
		func(v *Identity) { v.ChannelID = "9" }, func(v *Identity) { v.OwnerUserID = "9" },
		func(v *Identity) { v.Intents = 1 }, func(v *Identity) { v.CanViewChannel = false },
		func(v *Identity) { v.CanSendMessages = false },
	} {
		identity := validIdentity()
		mutate(&identity)
		if err := ValidateIdentity(identity, request); err == nil {
			t.Fatalf("accepted invalid identity: %#v", identity)
		}
	}
}

func TestFakeIsDeterministicAndRecordsOpen(t *testing.T) {
	fake := &Fake{IdentityDoc: validIdentity(), RunError: errors.New("stop")}
	fake.Queue(Event{ID: "2", Command: CommandStatus}, Event{ID: "1", Command: CommandRecent})
	request := validOpenRequest()
	session, err := fake.Open(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := session.Identity(context.Background())
	if err != nil || identity.ApplicationID != "4" {
		t.Fatalf("identity = %#v, %v", identity, err)
	}
	var got []string
	ready := false
	err = session.Run(context.Background(), func(value bool) { ready = value }, func(_ context.Context, event Event) error {
		got = append(got, event.ID)
		return nil
	})
	if err == nil || !ready || !reflect.DeepEqual(got, []string{"2", "1"}) || !reflect.DeepEqual(fake.OpenRequests(), []OpenRequest{request}) {
		t.Fatalf("ready = %v, run = %v, opens = %#v, err = %v", ready, got, fake.OpenRequests(), err)
	}
	if err := session.Close(); err != nil || fake.CloseCount() != 1 {
		t.Fatalf("close = %d, %v", fake.CloseCount(), err)
	}
}
