package uuid_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/klemen-forstneric/servicekit-go/uuid"
)

func TestIDerReturnsNonEmptyUniqueIDs(t *testing.T) {
	var d uuid.IDer
	a := d.ID()
	b := d.ID()
	assert.NotEmpty(t, a)
	assert.NotEmpty(t, b)
	assert.NotEqual(t, a, b)
}

func TestDeriveGivesOneIDPerName(t *testing.T) {
	id := uuid.Derive("usr_1:batch-1:0")

	assert.Equal(t, id, uuid.Derive("usr_1:batch-1:0"))
	assert.NotEqual(t, id, uuid.Derive("usr_1:batch-1:1"))
	assert.Regexp(t, `^[0-9a-f]{8}-[0-9a-f]{4}-5[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`, id)
}
