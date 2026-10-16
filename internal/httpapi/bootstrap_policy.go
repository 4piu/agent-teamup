package httpapi

import (
	"errors"
	"strings"
	"unicode/utf8"
)

const (
	maxAdapterIDBytes        = 128
	maxAdapterVersionBytes   = 128
	maxSubjectNamespaceBytes = 128
)

// ValidateAgentBootstrapIdentity checks the connector-controlled identity
// tuple. It is continuity data, not a configured permission or credential.
func ValidateAgentBootstrapIdentity(request AgentBootstrapRequest) error {
	if err := validateAdapterName(request.AdapterID, maxAdapterIDBytes, false); err != nil {
		return err
	}
	if err := validateAdapterName(request.AdapterVersion, maxAdapterVersionBytes, false); err != nil {
		return err
	}
	return validateAdapterName(request.SubjectNamespace, maxSubjectNamespaceBytes, true)
}

// validBuildRevision bounds a reported revision: it is only compared, never
// interpreted, and a build that isn't stamped reports a short placeholder.
func validBuildRevision(value string) bool {
	return value != "" && len(value) <= 128 && utf8.ValidString(value) && value == strings.TrimSpace(value)
}

func validateAdapterName(value string, maximum int, allowSlash bool) error {
	if value == "" || len(value) > maximum || !utf8.ValidString(value) || value != strings.TrimSpace(value) {
		return errors.New("must be a non-empty bounded UTF-8 name without surrounding whitespace")
	}
	previousSeparator := false
	for index, character := range value {
		alphanumeric := character >= 'a' && character <= 'z' || character >= '0' && character <= '9'
		separator := character == '.' || character == '-' || character == '_' || allowSlash && character == '/'
		if !alphanumeric && !separator {
			return errors.New("must contain only lowercase ASCII letters, digits, '.', '-', '_' and permitted '/'")
		}
		if separator && (index == 0 || previousSeparator) {
			return errors.New("must use non-empty name segments")
		}
		previousSeparator = separator
	}
	if previousSeparator {
		return errors.New("must end with a letter or digit")
	}
	return nil
}
