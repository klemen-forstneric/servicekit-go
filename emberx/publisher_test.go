package emberx_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/klemen-forstneric/ember"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/suite"

	"github.com/klemen-forstneric/servicekit-go/emberx"
)

type mockPublisher struct{ mock.Mock }

func (m *mockPublisher) Publish(ctx context.Context, events ...ember.Event) error {
	return m.Called(ctx, events).Error(0)
}

type testEvent struct{ id string }

func (e testEvent) Type() string {
	return "TestEvent"
}

func (e testEvent) EntityID() string {
	return e.id
}

type timeoutPublisherSuite struct {
	suite.Suite
	inner     *mockPublisher
	publisher *emberx.TimeoutPublisher
}

func TestTimeoutPublisherSuite(t *testing.T) {
	suite.Run(t, new(timeoutPublisherSuite))
}

func (s *timeoutPublisherSuite) SetupTest() {
	s.inner = &mockPublisher{}
	s.publisher = emberx.NewTimeoutPublisher(s.inner, 5*time.Second)
}

func (s *timeoutPublisherSuite) TestPublishesAllEvents() {
	s.inner.On("Publish", mock.Anything, []ember.Event{testEvent{id: "e1"}, testEvent{id: "e2"}}).Return(nil)

	s.NoError(s.publisher.Publish(context.Background(), testEvent{id: "e1"}, testEvent{id: "e2"}))
	s.inner.AssertExpectations(s.T())
}

func (s *timeoutPublisherSuite) TestPublishesAfterTheCallerIsGone() {
	s.inner.On("Publish", mock.Anything, mock.Anything).Return(nil).Run(func(args mock.Arguments) {
		s.NoError(args.Get(0).(context.Context).Err())
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	s.NoError(s.publisher.Publish(ctx, testEvent{id: "e1"}))
	s.inner.AssertNumberOfCalls(s.T(), "Publish", 1)
}

func (s *timeoutPublisherSuite) TestReportsAFailedPublishAsUnavailable() {
	down := errors.New("pulsar down")
	s.inner.On("Publish", mock.Anything, mock.Anything).Return(down)

	err := s.publisher.Publish(context.Background(), testEvent{id: "e1"})

	s.ErrorIs(err, emberx.ErrPublishUnavailable)
	s.ErrorIs(err, down)
}

func (s *timeoutPublisherSuite) TestGivesThePublishALimit() {
	s.inner.On("Publish", mock.Anything, mock.Anything).Return(nil).Run(func(args mock.Arguments) {
		deadline, limited := args.Get(0).(context.Context).Deadline()
		s.True(limited)
		s.WithinDuration(time.Now().Add(5*time.Second), deadline, time.Second)
	})

	s.NoError(s.publisher.Publish(context.Background(), testEvent{id: "e1"}))
	s.inner.AssertNumberOfCalls(s.T(), "Publish", 1)
}
