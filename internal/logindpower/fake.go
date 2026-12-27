package logindpower

import (
	"errors"
	"fmt"
)

// Fake is a login manager for tests: it records the calls and answers
// each method with what the test set for it.
type Fake struct {
	Calls   []string
	Answers map[string]error
	Results map[string][]any
	// Props are the properties; reading one that is not there fails
	// with PropErr, or as an unknown property.
	Props   map[string]any
	PropErr error
}

func (f *Fake) Get(property string) (any, error) {
	f.Calls = append(f.Calls, "Get "+property)
	if f.PropErr != nil {
		return nil, f.PropErr
	}
	v, ok := f.Props[property]
	if !ok {
		return nil, errors.New("no such property")
	}
	return v, nil
}

func (f *Fake) Call(method string, args ...any) ([]any, error) {
	f.Calls = append(f.Calls, fmt.Sprintf("%s%v", method, args))
	return f.Results[method], f.Answers[method]
}

// NoBus makes Connect fail, and returns the function that puts the old
// one back. A command's test binary calls it before anything else.
func NoBus() (restore func()) {
	return Use(nil)
}

// Use makes login the login manager that Connect reaches (nil: no bus).
func Use(login *Fake) (restore func()) {
	old := Connect
	Connect = func() (Caller, func(), error) {
		if login == nil {
			return nil, nil, errors.New("the tests have no system bus")
		}
		return login, func() {}, nil
	}
	return func() { Connect = old }
}
