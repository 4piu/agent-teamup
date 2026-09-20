package project

import "fmt"

// NotFoundError reports that no applicable project binding exists.
type NotFoundError struct {
	Start string
}

func (err *NotFoundError) Error() string {
	return fmt.Sprintf("project: no binding found from %q", err.Start)
}

// InvalidError reports an unreadable or invalid project path or binding.
type InvalidError struct {
	Path string
	Err  error
}

func (err *InvalidError) Error() string {
	return fmt.Sprintf("project: invalid %q: %v", err.Path, err.Err)
}

func (err *InvalidError) Unwrap() error {
	return err.Err
}

// ConflictError reports distinct bindings that apply at the same scope.
type ConflictError struct {
	Root       string
	FirstPath  string
	FirstID    string
	SecondPath string
	SecondID   string
}

func (err *ConflictError) Error() string {
	return fmt.Sprintf(
		"project: conflicting bindings at %q: %q identifies %s; %q identifies %s",
		err.Root,
		err.FirstPath,
		err.FirstID,
		err.SecondPath,
		err.SecondID,
	)
}
