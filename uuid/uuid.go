package uuid

import "github.com/google/uuid"

// IDer
type IDer struct{}

func (IDer) ID() string {
	return uuid.NewString()
}

func Derive(name string) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(name)).String()
}
