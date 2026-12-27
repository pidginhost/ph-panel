package staticsite

import (
	"context"
	"time"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// WithConfirmTime sets how long and how often Publish asks the node.
func (s *Service) WithConfirmTime(limit, poll time.Duration) *Service {
	s.confirmTime, s.confirmPoll = limit, poll
	return s
}

// WithSiteDialer puts wrap around the node dialer.
func (s *Service) WithSiteDialer(wrap func(SiteDialer) SiteDialer) *Service {
	s.dialSites = wrap(s.dialSites)
	return s
}

// WithClearTime shortens how long a Runner tries to remove a version whose
// site was turned off.
func (s *Service) WithClearTime(d time.Duration) *Service {
	s.clearTime = d
	return s
}

// WithAnswerTime sets how long Activate waits before it answers that the
// version is still being made live, and how long the node has to switch.
func (s *Service) WithAnswerTime(answer, node time.Duration) *Service {
	s.answerTime, s.switchTime = answer, node
	return s
}

// WithFolderTime bounds the calls that delete the folder of a removed
// domain, and what is waited on top when an answer is lost.
func (s *Service) WithFolderTime(limit, margin time.Duration) *Service {
	s.folders.limit, s.folders.margin = limit, margin
	return s
}

// WithLookTime sets how long the last reading of the versions takes before
// Activate answers that the work goes on.
func (s *Service) WithLookTime(d time.Duration) *Service {
	s.lookTime = d
	return s
}

// FinishActivations finishes lost, as listed some time before.
func (s *Service) FinishActivations(ctx context.Context, lost []models.StaticActivation) error {
	return s.finishActivations(ctx, lost)
}

// WithRevisionsTimes sets how long the node has to say what earlier versions
// take, and the waits after an attempt it did not confirm.
func (s *Service) WithRevisionsTimes(look time.Duration, delays ...time.Duration) *Service {
	s.revisions.lookTime, s.revisions.delays = look, delays
	return s
}
