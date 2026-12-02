package httpapi

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"runtime/pprof"
	"strconv"
	"time"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/session"
)

const ProfileContentType = "application/vnd.google.protobuf+gzip"

// ProfileSeconds validates the selection shared by the route and the CLI.
// The returned duration is zero for a named profile.
func ProfileSeconds(kind string, seconds *string) (int, error) {
	switch kind {
	case "cpu":
		if seconds == nil {
			return 30, nil
		}
		n, err := strconv.Atoi(*seconds)
		if err != nil || n < 1 || n > 120 {
			return 0, errors.New("seconds must be an integer from 1 to 120")
		}
		return n, nil
	case "heap", "allocs", "goroutine", "mutex", "block":
		if seconds != nil {
			return 0, errors.New("seconds is accepted only for the cpu profile")
		}
		return 0, nil
	default:
		return 0, fmt.Errorf("unknown profile kind %q", kind)
	}
}

func (server *Server) profile(writer http.ResponseWriter, request *http.Request, caller session.Session, _ chat.Actor) {
	if caller.Role != session.RoleOperator {
		writeError(writer, mapError(chat.ErrForbidden))
		return
	}
	if !server.profiling {
		writeError(writer, apiError{
			Status:  http.StatusConflict,
			Code:    "profiling_off",
			Message: `Profiling is off. Restart the server with TEAMUP_PROFILING=1: teamup server down, then TEAMUP_PROFILING=1 teamup server up -d.`,
		})
		return
	}

	kind := request.PathValue("kind")
	query, err := url.ParseQuery(request.URL.RawQuery)
	if err != nil || len(query) > 0 && (len(query) != 1 || len(query["seconds"]) != 1) {
		writeError(writer, invalidRequest(errors.New("only one seconds query parameter is accepted")))
		return
	}
	var value *string
	if values := query["seconds"]; len(values) == 1 {
		value = &values[0]
	}
	seconds, err := ProfileSeconds(kind, value)
	if err != nil {
		writeError(writer, invalidRequest(err))
		return
	}

	if seconds > 0 {
		server.cpuProfile(writer, request, time.Duration(seconds)*time.Second)
		return
	}
	writer.Header().Set("Content-Type", ProfileContentType)
	writer.Header().Set("Cache-Control", "no-store")
	// debug=0 returns the gzip protobuf, including for goroutines.
	_ = pprof.Lookup(kind).WriteTo(writer, 0)
}

func (server *Server) cpuProfile(writer http.ResponseWriter, request *http.Request, duration time.Duration) {
	if server.gate != nil {
		// Keep the passive operation alive without recording it as room use.
		reservation, err := server.gate.Reserve(request.Context())
		if err != nil {
			if request.Context().Err() == nil {
				writeError(writer, mapError(chat.ErrServerStopping))
			}
			return
		}
		defer reservation.Done()
	}
	if server.profileContext.Err() != nil {
		writeError(writer, mapError(chat.ErrServerStopping))
		return
	}

	// Hold the response until the runtime has finished writing the profile.
	// During a server stop we can still return the ordinary stopping error.
	var profile bytes.Buffer
	if err := pprof.StartCPUProfile(&profile); err != nil {
		writeError(writer, apiError{Status: http.StatusConflict, Code: "profile_busy", Message: "A CPU profile is already being recorded."})
		return
	}
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-request.Context().Done():
	case <-server.profileContext.Done():
	}
	pprof.StopCPUProfile()
	if request.Context().Err() != nil {
		return
	}
	if server.profileContext.Err() != nil {
		writeError(writer, mapError(chat.ErrServerStopping))
		return
	}
	writer.Header().Set("Content-Type", ProfileContentType)
	writer.Header().Set("Cache-Control", "no-store")
	_, _ = profile.WriteTo(writer)
}
