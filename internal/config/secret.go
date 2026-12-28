package config

import "fmt"

// SecretRef points at a secret value. Exactly one of Value, Env or File must be
// set.
type SecretRef struct {
	Value string `json:"value,omitempty"`
	Env   string `json:"env,omitempty"`
	File  string `json:"file,omitempty"`
}

func (s *SecretRef) IsSet() bool {
	return s != nil && (s.Value != "" || s.Env != "" || s.File != "")
}

func (s *SecretRef) validate(field string) error {
	if s == nil {
		return fmt.Errorf("%s: secret is required", field)
	}
	n := 0
	for _, v := range []string{s.Value, s.Env, s.File} {
		if v != "" {
			n++
		}
	}
	if n != 1 {
		return fmt.Errorf("%s: exactly one of value, env or file must be set", field)
	}
	return nil
}

// String never prints the secret itself.
func (s SecretRef) String() string {
	switch {
	case s.Value != "":
		return "<inline secret>"
	case s.Env != "":
		return "env:" + s.Env
	case s.File != "":
		return "file:" + s.File
	}
	return "<unset>"
}
