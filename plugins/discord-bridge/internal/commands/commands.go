// Package commands implements the provider-neutral Discord command contract.
// It deliberately performs no I/O; the service layer owns acknowledgements,
// Teamup calls, and durable interaction journals.
package commands

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/discord"
	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/teamup"
)

const (
	defaultRecentLimit  = 5
	maximumRecentLimit  = 10
	maximumArgumentsLen = 32768
)

var (
	memberIDPattern  = regexp.MustCompile(`^mem_[0-9a-hjkmnp-tv-z]{26}$`)
	channelIDPattern = regexp.MustCompile(`^chn_[0-9a-hjkmnp-tv-z]{26}$`)
	projectIDPattern = regexp.MustCompile(`^prj_[0-9a-hjkmnp-tv-z]{26}$`)
	methodIDPattern  = regexp.MustCompile(`^[a-z0-9._-]+/[a-z0-9._/-]+$`)
	discordIDPattern = regexp.MustCompile(`^[1-9][0-9]{0,19}$`)
	importanceSet    = map[string]struct{}{"low": {}, "normal": {}, "high": {}, "critical": {}}

	ErrUnauthorized = errors.New("Discord interaction is outside the configured bridge scope")
	ErrMalformed    = errors.New("Discord command is malformed")
)

// Scope is the already authenticated Discord identity and configured profile.
type Scope struct {
	ApplicationID string
	GuildID       string
	ChannelID     string
	OwnerUserID   string
}

type Parsed struct {
	Command discord.Command
	Send    *SendOptions
	Recent  *RecentOptions
}

type SendOptions struct {
	ChannelID     string
	RecipientID   string
	Content       string
	Importance    string
	MethodID      string
	MethodVersion int64
	Arguments     json.RawMessage
	HasMethodID   bool
	HasVersion    bool
	HasArguments  bool
}

type RecentOptions struct {
	ChannelID string
	Limit     int
}

// Parse validates the configured identity tuple before inspecting any Teamup
// selector or content option. Options are strict, unique, and command-specific.
func Parse(event discord.Event, scope Scope) (Parsed, error) {
	if !discordIDPattern.MatchString(scope.ApplicationID) || !discordIDPattern.MatchString(scope.GuildID) ||
		!discordIDPattern.MatchString(scope.ChannelID) || !discordIDPattern.MatchString(scope.OwnerUserID) ||
		event.ApplicationID != scope.ApplicationID ||
		event.GuildID != scope.GuildID || event.ChannelID != scope.ChannelID || event.UserID != scope.OwnerUserID {
		return Parsed{}, ErrUnauthorized
	}
	if event.Malformed || !discordIDPattern.MatchString(event.ID) || event.Token == "" ||
		len(event.Token) > discord.MaximumInteractionTokenBytes || !utf8.ValidString(event.Token) ||
		len(event.Options) > discord.MaximumOptionCount {
		return Parsed{}, ErrMalformed
	}
	options, err := optionMap(event.Options)
	if err != nil {
		return Parsed{}, err
	}
	switch event.Command {
	case discord.CommandSend:
		send, err := parseSend(options)
		if err != nil {
			return Parsed{}, err
		}
		return Parsed{Command: event.Command, Send: &send}, nil
	case discord.CommandStatus:
		if len(options) != 0 {
			return Parsed{}, malformed("status accepts no options")
		}
		return Parsed{Command: event.Command}, nil
	case discord.CommandRecent:
		recent, err := parseRecent(options)
		if err != nil {
			return Parsed{}, err
		}
		return Parsed{Command: event.Command, Recent: &recent}, nil
	default:
		return Parsed{}, malformed("unknown command")
	}
}

func optionMap(values []discord.Option) (map[string]discord.Option, error) {
	result := make(map[string]discord.Option, len(values))
	for _, option := range values {
		if option.Name == "" || len(option.Name) > discord.MaximumOptionNameBytes || !utf8.ValidString(option.Name) {
			return nil, malformed("invalid option name")
		}
		if _, exists := result[option.Name]; exists {
			return nil, malformed("duplicate option")
		}
		if option.Kind != discord.OptionKindString && option.Kind != discord.OptionKindInteger {
			return nil, malformed("invalid option type")
		}
		if option.Kind == discord.OptionKindString && (len(option.String) > discord.MaximumOptionStringBytes || !utf8.ValidString(option.String)) {
			return nil, malformed("invalid option value")
		}
		result[option.Name] = option
	}
	return result, nil
}

func parseSend(options map[string]discord.Option) (SendOptions, error) {
	allowed := map[string]discord.OptionKind{
		"channel": discord.OptionKindString, "recipient": discord.OptionKindString,
		"content": discord.OptionKindString, "importance": discord.OptionKindString,
		"method_id": discord.OptionKindString, "method_version": discord.OptionKindInteger,
		"arguments": discord.OptionKindString,
	}
	if err := validateOptionKinds(options, allowed); err != nil {
		return SendOptions{}, err
	}
	for _, required := range []string{"channel", "recipient", "content", "importance"} {
		if _, ok := options[required]; !ok {
			return SendOptions{}, malformed("missing required send option")
		}
	}
	result := SendOptions{
		ChannelID: options["channel"].String, RecipientID: options["recipient"].String,
		Content: options["content"].String, Importance: options["importance"].String,
	}
	if !channelIDPattern.MatchString(result.ChannelID) || !memberIDPattern.MatchString(result.RecipientID) {
		return SendOptions{}, malformed("invalid Teamup selector")
	}
	if result.Content == "" || !utf8.ValidString(result.Content) || strings.ContainsRune(result.Content, '\x00') {
		return SendOptions{}, malformed("content must be non-empty, NUL-free UTF-8")
	}
	if _, ok := importanceSet[result.Importance]; !ok {
		return SendOptions{}, malformed("invalid importance")
	}
	if option, ok := options["method_id"]; ok {
		result.HasMethodID, result.MethodID = true, option.String
		if len(result.MethodID) > 200 || !methodIDPattern.MatchString(result.MethodID) {
			return SendOptions{}, malformed("invalid method ID")
		}
	}
	if option, ok := options["method_version"]; ok {
		result.HasVersion, result.MethodVersion = true, option.Integer
		if result.MethodVersion < 1 {
			return SendOptions{}, malformed("invalid method version")
		}
	}
	if option, ok := options["arguments"]; ok {
		result.HasArguments = true
		arguments, err := canonicalJSONObject(option.String, maximumArgumentsLen)
		if err != nil {
			return SendOptions{}, malformed("arguments must be a bounded JSON object")
		}
		result.Arguments = arguments
	}
	return result, nil
}

func parseRecent(options map[string]discord.Option) (RecentOptions, error) {
	if err := validateOptionKinds(options, map[string]discord.OptionKind{
		"channel": discord.OptionKindString, "limit": discord.OptionKindInteger,
	}); err != nil {
		return RecentOptions{}, err
	}
	result := RecentOptions{Limit: defaultRecentLimit}
	if option, ok := options["channel"]; ok {
		if !channelIDPattern.MatchString(option.String) {
			return RecentOptions{}, malformed("invalid Teamup channel")
		}
		result.ChannelID = option.String
	}
	if option, ok := options["limit"]; ok {
		if option.Integer < 1 || option.Integer > maximumRecentLimit {
			return RecentOptions{}, malformed("recent limit must be between 1 and 10")
		}
		result.Limit = int(option.Integer)
	}
	return result, nil
}

// BuildRecentQuery constructs the bounded read-only backward history request.
// It never uses or mutates the human inbox cursor.
func BuildRecentQuery(options RecentOptions, humanMemberID string, throughSequence int64) (url.Values, error) {
	if !memberIDPattern.MatchString(humanMemberID) || throughSequence < 0 || options.Limit < 1 || options.Limit > maximumRecentLimit {
		return nil, errors.New("invalid recent-message query")
	}
	if options.ChannelID != "" && !channelIDPattern.MatchString(options.ChannelID) {
		return nil, errors.New("invalid recent-message channel")
	}
	query := url.Values{
		"recipient_member_id":   []string{humanMemberID},
		"at_or_before_sequence": []string{strconv.FormatInt(throughSequence, 10)},
		"limit":                 []string{strconv.Itoa(options.Limit)},
	}
	if options.ChannelID != "" {
		query.Set("channel_id", options.ChannelID)
	}
	return query, nil
}

func validateOptionKinds(options map[string]discord.Option, allowed map[string]discord.OptionKind) error {
	for name, option := range options {
		kind, ok := allowed[name]
		if !ok || option.Kind != kind {
			return malformed("unknown option or wrong option type")
		}
	}
	return nil
}

func malformed(detail string) error { return fmt.Errorf("%w: %s", ErrMalformed, detail) }

func canonicalJSONObject(input string, maximum int) (json.RawMessage, error) {
	if input == "" || len(input) > maximum || !utf8.ValidString(input) {
		return nil, ErrMalformed
	}
	decoder := json.NewDecoder(strings.NewReader(input))
	decoder.UseNumber()
	var value map[string]any
	if err := decoder.Decode(&value); err != nil || value == nil {
		return nil, ErrMalformed
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, ErrMalformed
	}
	encoded, err := json.Marshal(value)
	if err != nil || len(encoded) > maximum {
		return nil, ErrMalformed
	}
	return encoded, nil
}

// Room is the bounded current projection needed to validate one send command.
// It contains no native connector subject or session authority.
type Room struct {
	ProjectID string
	Members   map[string]Member
	Channels  map[string]Channel
}

type Member struct {
	ID           string `json:"id"`
	Kind         string `json:"kind"`
	DisplayName  string `json:"display_name"`
	Status       string `json:"status"`
	Online       bool   `json:"online"`
	Availability string
	WorkState    string
	Methods      []Method
}

type Method struct {
	ID                    string
	Version               int64
	Label                 string
	MaximumArgumentsBytes int
}

type Channel struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

// RoomFromSnapshot strictly extracts the public room fields used by commands.
func RoomFromSnapshot(snapshot teamup.Snapshot) (Room, error) {
	if !projectIDPattern.MatchString(snapshot.Project.ProjectID) || len(snapshot.Members) > 256 || len(snapshot.Channels) > 256 {
		return Room{}, errors.New("invalid Teamup snapshot")
	}
	room := Room{ProjectID: snapshot.Project.ProjectID, Members: map[string]Member{}, Channels: map[string]Channel{}}
	for _, raw := range snapshot.Members {
		var member Member
		if err := decodeProjection(raw, &member); err != nil || !memberIDPattern.MatchString(member.ID) ||
			(member.Kind != "human" && member.Kind != "agent") || (member.Status != "active" && member.Status != "dismissed") {
			return Room{}, errors.New("invalid Teamup member projection")
		}
		if _, duplicate := room.Members[member.ID]; duplicate {
			return Room{}, errors.New("duplicate Teamup member projection")
		}
		room.Members[member.ID] = member
	}
	for _, raw := range snapshot.Channels {
		var channel Channel
		if err := decodeProjection(raw, &channel); err != nil || !channelIDPattern.MatchString(channel.ID) ||
			(channel.Status != "active" && channel.Status != "archived") {
			return Room{}, errors.New("invalid Teamup channel projection")
		}
		if _, duplicate := room.Channels[channel.ID]; duplicate {
			return Room{}, errors.New("duplicate Teamup channel projection")
		}
		room.Channels[channel.ID] = channel
	}
	var live struct {
		Members []struct {
			MemberID    string `json:"member_id"`
			Online      bool   `json:"online"`
			AgentStatus *struct {
				Methods []struct {
					MethodID              string `json:"method_id"`
					ContractVersion       int64  `json:"contract_version"`
					DisplayLabel          string `json:"display_label"`
					MaximumArgumentsBytes int    `json:"maximum_arguments_bytes"`
				} `json:"methods"`
				Availability struct {
					State string `json:"state"`
				} `json:"availability"`
				WorkState string `json:"work_state"`
			} `json:"agent_status,omitempty"`
		} `json:"members"`
		Runtime struct {
			State string `json:"state"`
		} `json:"runtime"`
	}
	if len(snapshot.Live) == 0 || json.Unmarshal(snapshot.Live, &live) != nil || len(live.Members) > 256 ||
		(live.Runtime.State != "ready" && live.Runtime.State != "stopping") {
		return Room{}, errors.New("invalid Teamup live projection")
	}
	seen := map[string]bool{}
	for _, current := range live.Members {
		member, ok := room.Members[current.MemberID]
		if !ok || seen[current.MemberID] {
			return Room{}, errors.New("invalid Teamup live member projection")
		}
		seen[current.MemberID] = true
		member.Online = current.Online
		if current.AgentStatus != nil {
			if member.Kind != "agent" || !current.Online || len(current.AgentStatus.Methods) > 32 {
				return Room{}, errors.New("invalid Teamup live agent projection")
			}
			member.Availability = current.AgentStatus.Availability.State
			member.WorkState = current.AgentStatus.WorkState
			methodKeys := map[string]bool{}
			for _, method := range current.AgentStatus.Methods {
				key := fmt.Sprintf("%s\x00%d", method.MethodID, method.ContractVersion)
				if !methodIDPattern.MatchString(method.MethodID) || method.ContractVersion < 1 ||
					method.MaximumArgumentsBytes < 1 || method.MaximumArgumentsBytes > maximumArgumentsLen || methodKeys[key] {
					return Room{}, errors.New("invalid Teamup agent method projection")
				}
				methodKeys[key] = true
				member.Methods = append(member.Methods, Method{ID: method.MethodID, Version: method.ContractVersion,
					Label: method.DisplayLabel, MaximumArgumentsBytes: method.MaximumArgumentsBytes})
			}
		}
		room.Members[current.MemberID] = member
	}
	return room, nil
}

func decodeProjection(raw json.RawMessage, target any) error { return json.Unmarshal(raw, target) }

// BuildSend revalidates the selected room entities and cross-field rules, then
// constructs the exact public Teamup bridge request.
func BuildSend(event discord.Event, options SendOptions, room Room) (teamup.BridgeMessageRequest, string, error) {
	if !channelIDPattern.MatchString(options.ChannelID) || !memberIDPattern.MatchString(options.RecipientID) ||
		options.Content == "" || len(options.Content) > discord.MaximumOptionStringBytes || !utf8.ValidString(options.Content) {
		return teamup.BridgeMessageRequest{}, "", errors.New("invalid send command")
	}
	if _, ok := importanceSet[options.Importance]; !ok {
		return teamup.BridgeMessageRequest{}, "", errors.New("invalid send importance")
	}
	if !discordIDPattern.MatchString(event.ApplicationID) || !discordIDPattern.MatchString(event.ID) || !discordIDPattern.MatchString(event.UserID) {
		return teamup.BridgeMessageRequest{}, "", errors.New("invalid Discord interaction identity")
	}
	channel, ok := room.Channels[options.ChannelID]
	if !ok || channel.Status != "active" {
		return teamup.BridgeMessageRequest{}, "", errors.New("Teamup channel is unavailable")
	}
	recipient, ok := room.Members[options.RecipientID]
	if !ok || recipient.Status != "active" {
		return teamup.BridgeMessageRequest{}, "", errors.New("Teamup recipient is unavailable")
	}
	request := teamup.BridgeMessageRequest{
		ChannelID: options.ChannelID, RecipientMemberIDs: []string{options.RecipientID}, Importance: options.Importance,
		Content:       teamup.Content{Format: "text/plain", Text: options.Content},
		CorrelationID: "discord-interaction:" + event.ID, OfflineAgentBehavior: "reject",
		ExternalActor: teamup.ExternalActor{ExternalSystem: "discord", ExternalActorRef: event.UserID},
	}
	anyMethod := options.HasMethodID || options.HasVersion || options.HasArguments
	if recipient.Kind == "human" {
		if anyMethod {
			return teamup.BridgeMessageRequest{}, "", errors.New("human recipients do not accept agent delivery options")
		}
	} else {
		if !recipient.Online {
			return teamup.BridgeMessageRequest{}, "", errors.New("offline agents cannot be addressed from Discord")
		}
		if !options.HasMethodID || !options.HasVersion {
			return teamup.BridgeMessageRequest{}, "", errors.New("online agent recipients require a method ID and version")
		}
		arguments := options.Arguments
		if !options.HasArguments {
			arguments = json.RawMessage(`{}`)
		} else {
			canonical, err := canonicalJSONObject(string(arguments), maximumArgumentsLen)
			if err != nil {
				return teamup.BridgeMessageRequest{}, "", errors.New("delivery arguments must be a JSON object")
			}
			arguments = canonical
		}
		method, supported := supportedMethod(recipient.Methods, options.MethodID, options.MethodVersion)
		if !supported {
			return teamup.BridgeMessageRequest{}, "", errors.New("selected delivery method is not currently supported")
		}
		maximum := method.MaximumArgumentsBytes
		if maximum <= 0 || maximum > maximumArgumentsLen {
			return teamup.BridgeMessageRequest{}, "", errors.New("selected delivery method has an invalid argument bound")
		}
		if len(arguments) > maximum {
			return teamup.BridgeMessageRequest{}, "", errors.New("delivery arguments exceed the advertised bound")
		}
		request.AgentDelivery = &teamup.AgentDelivery{MethodID: options.MethodID, ContractVersion: options.MethodVersion, Arguments: arguments}
	}
	return request, IdempotencyKey(event.ApplicationID, event.ID), nil
}

func supportedMethod(methods []Method, id string, version int64) (Method, bool) {
	for _, method := range methods {
		if method.ID == id && method.Version == version {
			return method, true
		}
	}
	return Method{}, false
}

// IdempotencyKey is stable, opaque, bounded, and contains no provider token.
func IdempotencyKey(applicationID, interactionID string) string {
	digest := sha256.Sum256([]byte(applicationID + "\x00" + interactionID))
	return "discord." + hex.EncodeToString(digest[:])
}
