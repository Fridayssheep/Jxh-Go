package joinrequests

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/zjutjh/jxh-go/internal/management/audit"
	"github.com/zjutjh/jxh-go/internal/management/auth"
	"github.com/zjutjh/jxh-go/internal/platform/safego"
)

const (
	defaultAutoApprovalInterval = 5 * time.Second
	defaultAutoApprovalBatch    = 20
	defaultRecoveryBatch        = 100
)

func (s *Service) RunAutoApprover(ctx context.Context) {
	s.runAutoApprovalRound(ctx)
	ticker := time.NewTicker(defaultAutoApprovalInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.runAutoApprovalRound(ctx)
		}
	}
}

func (s *Service) ProcessAutoApprovals(ctx context.Context) error {
	if !s.approver.JoinRequestDecisionAvailable() {
		return ErrDependencyUnavailable
	}
	candidates, err := s.store.ListAutoCandidates(ctx, s.now().UTC(), defaultAutoApprovalBatch)
	if err != nil {
		return fmt.Errorf("list automatic join approval candidates: %w", err)
	}
	var processErrors []error
	for _, candidate := range candidates {
		if ctx.Err() != nil {
			return errors.Join(append(processErrors, ctx.Err())...)
		}
		request := s.normalizeRequest(candidate.Request)
		action, review, eligible, reviewErr := s.automaticDecision(ctx, request, candidate.Policy)
		if reviewErr != nil {
			s.recordReviewFailure(ctx, request, candidate.Policy, review, &processErrors)
			processErrors = append(processErrors, reviewErr)
			continue
		}
		if !eligible {
			continue
		}
		externalReason := ""
		decisionReason := review.Reason
		if action == ActionReject {
			externalReason = strings.TrimSpace(s.autoRejectReasons.AutoRejectReason())
			if !validText(externalReason, 500, false) {
				processErrors = append(processErrors, fmt.Errorf("load automatic rejection message: %w", ErrInvalidData))
				continue
			}
			decisionReason = externalReason
		}
		fields := cloneApplicantFields(*request.AIParse.Fields)
		ruleVersion := AutoApprovalRuleVersion
		key := automaticDecisionKey(request.ID, request.Version, ruleVersion, action)
		policyRevision := candidate.Policy.Version
		startedAt := s.now().UTC()
		actorName := "automatic_join_approval"
		if action == ActionReject {
			actorName = "automatic_join_rejection"
		}
		var expectedEvidence *MajorEvidence
		if review.Evidence != nil {
			cloned := *review.Evidence
			cloned.MajorCounts = append([]MajorCount(nil), review.Evidence.MajorCounts...)
			expectedEvidence = &cloned
		}
		reservation, err := s.store.BeginDecisions(ctx, BeginMutation{
			Context: MutationContext{
				Actor:   audit.Actor{Type: audit.ActorSystem, DisplayName: actorName},
				Request: auth.MutationContext{RequestID: key}, OccurredAt: startedAt,
			},
			GroupID: request.Group.ID, Items: []VersionedRequest{{ID: request.ID, Version: request.Version}},
			Action: action, Source: SourceAutomatic, Reason: &decisionReason, IdempotencyKey: key,
			ProcessingExpiresAt: startedAt.Add(s.processingLease), PolicyRevision: &policyRevision, RuleVersion: &ruleVersion,
			ExpectedEvidence: expectedEvidence,
			FieldSnapshots:   map[string]ApplicantFields{request.ID: fields},
			ReviewSnapshots:  map[string]AutomaticReview{request.ID: review},
		})
		if err != nil {
			if errors.Is(err, ErrConflict) || errors.Is(err, ErrIdempotencyConflict) {
				continue
			}
			processErrors = append(processErrors, fmt.Errorf("begin automatic join decision: %w", err))
			continue
		}
		if len(reservation.Items) != 1 {
			processErrors = append(processErrors, ErrInvalidData)
			continue
		}
		item := reservation.Items[0]
		if reservation.Replay {
			if !validRequest(item.Request, true) || !validDecision(item.Decision) ||
				item.Request.ID != request.ID || item.Decision.RequestID != request.ID || item.Decision.Action != action {
				processErrors = append(processErrors, ErrInvalidData)
			}
			continue
		}
		if !validReservedItem(item, request.ID, action) {
			processErrors = append(processErrors, ErrInvalidData)
			continue
		}
		if _, err := s.execute(ctx, item, externalReason); err != nil &&
			!errors.Is(err, ErrExternalFailure) && !errors.Is(err, ErrDependencyUnavailable) {
			processErrors = append(processErrors, err)
		}
	}
	return errors.Join(processErrors...)
}

func (s *Service) recordReviewFailure(ctx context.Context, request Request, policy Policy, review AutomaticReview, processErrors *[]error) {
	saved, err := s.store.RecordAutomaticReviewFailure(ctx, ReviewFailureMutation{
		Context: MutationContext{
			Actor:   audit.Actor{Type: audit.ActorSystem, DisplayName: "automatic_join_approval"},
			Request: auth.MutationContext{RequestID: request.ID}, OccurredAt: s.now().UTC(),
		},
		RequestID: request.ID, ExpectedVersion: request.Version, Review: review,
		RetryEnabled: policy.AIRetryEnabled, MaxRetries: policy.AIRetryMaxAttempts,
	})
	if err != nil {
		if !errors.Is(err, ErrConflict) && !errors.Is(err, ErrNotFound) {
			*processErrors = append(*processErrors, fmt.Errorf("record automatic review retry state: %w", err))
		}
		return
	}
	reason := "join_request_auto_review_retry_scheduled"
	if saved.Retry.ReviewPaused {
		reason = "join_request_auto_review_paused"
	}
	s.publish(saved.ID, saved.Version, reason)
}

func (s *Service) RecoverInterrupted(ctx context.Context) error {
	requests, err := s.store.RecoverExpiredDecisions(ctx, s.now().UTC(), defaultRecoveryBatch)
	if err != nil {
		return fmt.Errorf("recover interrupted join request decisions: %w", err)
	}
	for _, request := range requests {
		if !validRequest(request, true) || request.DecisionStatus != DecisionUnknown {
			return ErrInvalidData
		}
		s.publish(request.ID, request.Version, "join_request_decision_recovered")
	}
	return nil
}

func (s *Service) runAutoApprovalRound(ctx context.Context) {
	defer safego.Recover("automatic join approval")
	if err := s.RecoverInterrupted(ctx); err != nil && ctx.Err() == nil {
		log.Printf("recover interrupted join request decisions failed: %v", err)
	}
	if err := s.ProcessAutoApprovals(ctx); err != nil && ctx.Err() == nil && !errors.Is(err, ErrDependencyUnavailable) {
		log.Printf("automatic join approval round failed: %v", err)
	}
}

func (s *Service) automaticDecision(ctx context.Context, request Request, policy Policy) (Action, AutomaticReview, bool, error) {
	if !validRequest(request, true) || !validPolicy(policy) || policy.GroupID != request.Group.ID ||
		request.SubType != SubTypeAdd || request.DecisionStatus != DecisionPending || request.AIParse.Status != AIParseSucceeded ||
		request.AIParse.Fields == nil {
		return "", AutomaticReview{}, false, nil
	}
	now := s.now().In(s.location)
	review := AutomaticReview{
		RuleVersion: AutoApprovalRuleVersion,
		Roster:      RosterAssessment{Status: RosterNotConfigured, NameStatus: RosterNameNotChecked},
		ReviewedAt:  now.UTC(),
	}
	studentID := optionalValue(request.AIParse.Fields.StudentID)
	review.StudentID = CheckStudentID(studentID, now)
	rosterMajor := ""
	reject := func(code, reason string) (Action, AutomaticReview, bool, error) {
		review.Outcome, review.ReasonCode, review.Reason = ReviewRejected, code, reason
		return ActionReject, review, policy.AutoReject, nil
	}
	if !review.StudentID.LengthValid {
		return reject("student_id_length_invalid", "学号长度必须为 12 位。")
	}
	if !review.StudentID.Numeric {
		return reject("student_id_not_numeric", "学号必须全部由数字组成。")
	}
	if !review.StudentID.YearValid {
		return reject("enrollment_year_mismatch", fmt.Sprintf("学号中的入学年份为 %s，当前应为 %s。", review.StudentID.EnrollmentYear, review.StudentID.ExpectedYear))
	}
	roster, err := s.rosterReader.Lookup(ctx, studentID)
	if err != nil {
		review.Outcome, review.Roster.Status, review.ReasonCode, review.Reason = ReviewDependencyPending, RosterUnavailable, "roster_unavailable", "录取名单服务暂时不可用，等待重试。"
		return "", review, false, fmt.Errorf("lookup admission roster: %w", ErrDependencyUnavailable)
	}
	if roster.Configured {
		version := roster.DatasetVersion
		review.Roster.DatasetVersion = &version
		if !roster.Found {
			review.Roster.Status = RosterNotFound
			return reject("student_not_in_roster", "当前录取名单中未找到该学号。")
		}
		review.Roster.Status = RosterMatched
		// A roster major is authoritative context for the AI, not a backend string-matching
		// decision. Even textually equal names are passed through the same semantic judge so
		// all equivalence and conflict decisions use one consistent policy.
		rosterMajor = strings.TrimSpace(roster.Major)
	}
	if !request.AIParse.Fields.Valid {
		review.Outcome, review.ReasonCode, review.Reason = ReviewDependencyPending, "applicant_fields_uncertain", "AI 未能完整提取姓名、学号或专业，申请保留给人工处理，不执行自动拒绝。"
		return "", review, false, nil
	}
	if roster.Configured && roster.Found {
		rosterName := strings.TrimSpace(roster.Name)
		if rosterName == "" {
			review.Roster.NameStatus = RosterNameMissing
			review.Outcome, review.ReasonCode, review.Reason = ReviewDependencyPending, "roster_name_missing", "录取名单中的该学号缺少姓名，无法完成严格身份校验，请重新导入名单或人工处理。"
			return "", review, false, nil
		}
		if optionalValue(request.AIParse.Fields.Name) != rosterName {
			review.Roster.NameStatus = RosterNameMismatch
			return reject("roster_name_mismatch", "申请姓名与录取名单中该学号对应的姓名不一致。")
		}
		review.Roster.NameStatus = RosterNameMatched
		if rosterMajor == "" {
			review.Outcome, review.ReasonCode, review.Reason = ReviewDependencyPending, "roster_major_missing", "录取名单中的该学号缺少专业，无法完成 AI 专业校验，请重新导入名单或人工处理。"
			return "", review, false, nil
		}
	}
	evidence, err := s.store.GetMajorEvidence(ctx, review.StudentID.EnrollmentYear, review.StudentID.MajorCode)
	if err != nil {
		review.Outcome, review.ReasonCode, review.Reason = ReviewDependencyPending, "evidence_unavailable", "专业代码证据库暂时不可用，等待重试。"
		return "", review, false, fmt.Errorf("load major code evidence: %w", ErrDependencyUnavailable)
	}
	review.Evidence = &evidence
	if evidence.TotalSamples < MinimumEvidenceSamples && rosterMajor == "" {
		judgement := MajorCodeJudgement{Decision: MajorCodeUncertain, Confidence: ConfidenceLow, Reason: fmt.Sprintf("同届该专业代码仅有 %d 条有效样本，不足以构成冲突多数，证据校验放行。", evidence.TotalSamples)}
		review.Judgement = &judgement
		review.Outcome, review.ReasonCode, review.Reason = ReviewPassed, "major_evidence_not_blocking", judgement.Reason
		return ActionApprove, review, policy.Enabled, nil
	}
	if s.majorCodeJudge == nil {
		review.Outcome, review.ReasonCode, review.Reason = ReviewDependencyPending, "major_judge_unavailable", "AI 专业判断服务未配置，等待人工处理或服务恢复。"
		return "", review, false, fmt.Errorf("judge major code: %w", ErrDependencyUnavailable)
	}
	judgement, err := s.majorCodeJudge.Judge(ctx, MajorCodeJudgeInput{
		EnrollmentYear: evidence.EnrollmentYear, MajorCode: evidence.MajorCode,
		ApplicantMajor: optionalValue(request.AIParse.Fields.Major), TotalSamples: evidence.TotalSamples,
		MajorCounts: append([]MajorCount(nil), evidence.MajorCounts...), EvidenceVersion: evidence.Version,
		RosterMajor: rosterMajor,
	})
	if err != nil {
		// Log detailed error for diagnostics before wrapping
		log.Printf("WARN: AI major judge failed for %s-%s: %v", evidence.EnrollmentYear, evidence.MajorCode, err)
		review.Outcome, review.ReasonCode, review.Reason = ReviewDependencyPending, "major_judge_unavailable", "AI 专业判断服务暂时不可用，等待重试。"
		return "", review, false, fmt.Errorf("judge major code: %w", ErrDependencyUnavailable)
	}
	review.Judgement = &judgement
	if rosterMajor != "" {
		if judgement.Decision == MajorCodeMismatch && judgement.Confidence == ConfidenceHigh {
			review.Roster.Status = RosterMajorMismatch
			return reject("roster_major_mismatch", judgement.Reason)
		}
		if judgement.Decision != MajorCodeMatch || judgement.Confidence != ConfidenceHigh {
			review.Outcome, review.ReasonCode, review.Reason = ReviewDependencyPending, "roster_major_uncertain", "AI 无法高置信确认申请专业与录取名单专业一致，保留人工处理。"
			return "", review, false, nil
		}
		review.Outcome, review.ReasonCode, review.Reason = ReviewPassed, "roster_major_matched", judgement.Reason
		return ActionApprove, review, policy.Enabled, nil
	}
	judgement, err = tallyMajorAssessments(evidence, judgement)
	if err != nil {
		review.Outcome, review.ReasonCode, review.Reason = ReviewDependencyPending, "major_judge_invalid", "AI 专业判断结果不完整，等待重试。"
		return "", review, false, fmt.Errorf("validate major code judgement: %w", err)
	}
	review.Judgement = &judgement
	if hasRejectableMajorityConflict(evidence.TotalSamples, judgement.ConflictingSamples) {
		reason := fmt.Sprintf("%s（明确冲突 %d/%d 条，严格超过半数。）", judgement.Reason, judgement.ConflictingSamples, evidence.TotalSamples)
		return reject("major_code_majority_conflict", reason)
	}
	reason := fmt.Sprintf("%s（明确冲突 %d/%d 条，未超过半数。）", judgement.Reason, judgement.ConflictingSamples, evidence.TotalSamples)
	review.Outcome, review.ReasonCode, review.Reason = ReviewPassed, "automatic_review_passed", reason
	return ActionApprove, review, policy.Enabled, nil
}

const (
	automaticRetryBaseDelay = 5 * time.Minute
	automaticRetryMaxDelay  = 6 * time.Hour
)

// AutomaticRetryBackoff returns the delay before the Nth automatic retry
// (1-based). The delay doubles from five minutes and caps at six hours.
func AutomaticRetryBackoff(retry uint64) time.Duration {
	if retry < 1 {
		retry = 1
	}
	delay := automaticRetryBaseDelay
	for index := uint64(1); index < retry; index++ {
		if delay >= automaticRetryMaxDelay {
			return automaticRetryMaxDelay
		}
		delay *= 2
	}
	if delay > automaticRetryMaxDelay {
		return automaticRetryMaxDelay
	}
	return delay
}

func hasRejectableMajorityConflict(totalSamples, conflictingSamples uint64) bool {
	return totalSamples >= MinimumEvidenceSamples && conflictingSamples > totalSamples/2
}

func tallyMajorAssessments(evidence MajorEvidence, judgement MajorCodeJudgement) (MajorCodeJudgement, error) {
	if len(judgement.Assessments) != len(evidence.MajorCounts) {
		return MajorCodeJudgement{}, ErrAssessmentCountMismatch
	}
	counts := make(map[string]uint64, len(evidence.MajorCounts))
	judgement.MatchingSamples = 0
	judgement.ConflictingSamples = 0
	judgement.UncertainSamples = 0
	for _, item := range evidence.MajorCounts {
		if item.Major == "" || item.Count == 0 {
			return MajorCodeJudgement{}, ErrEmptyMajorInEvidence
		}
		if _, exists := counts[item.Major]; exists {
			return MajorCodeJudgement{}, ErrDuplicateMajorInEvidence
		}
		counts[item.Major] = item.Count
	}
	seen := make(map[string]struct{}, len(judgement.Assessments))
	for _, assessment := range judgement.Assessments {
		count, exists := counts[assessment.Major]
		if !exists {
			return MajorCodeJudgement{}, ErrAssessmentMajorNotFound
		}
		if _, duplicate := seen[assessment.Major]; duplicate {
			return MajorCodeJudgement{}, ErrDuplicateMajorInAssessment
		}
		seen[assessment.Major] = struct{}{}
		switch assessment.Relation {
		case MajorAssessmentMatch:
			judgement.MatchingSamples += count
		case MajorAssessmentConflict:
			judgement.ConflictingSamples += count
		case MajorAssessmentUncertain:
			judgement.UncertainSamples += count
		default:
			return MajorCodeJudgement{}, ErrInvalidAssessmentRelation
		}
	}
	if judgement.MatchingSamples+judgement.ConflictingSamples+judgement.UncertainSamples != evidence.TotalSamples {
		return MajorCodeJudgement{}, ErrSampleCountMismatch
	}
	return judgement, nil
}

func automaticDecisionKey(requestID string, requestVersion, ruleVersion uint64, action Action) string {
	digest := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d\x00%d\x00%s", requestID, requestVersion, ruleVersion, action)))
	return "auto-" + base64.RawURLEncoding.EncodeToString(digest[:])
}
