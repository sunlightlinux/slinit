package service

import (
	"context"
	"os/exec"
	"syscall"
)

// hasExecCondition reports whether an exec-condition is among the
// service's predicates.
func (sr *ServiceRecord) hasExecCondition() bool {
	for _, p := range sr.predicates {
		if p.Kind == PredExecCondition {
			return true
		}
	}
	return false
}

// execConditionsAnswered reports whether answers has one for each
// exec-condition: none of their commands is run.
func execConditionsAnswered(preds []Predicate, answers map[int]predResult) bool {
	for i, p := range preds {
		if _, ok := answers[i]; !ok && p.Kind == PredExecCondition {
			return false
		}
	}
	return true
}

// bringUpPredicatesLocked evaluates the predicates of a start, and goes on
// with rest, the rest of BringUp, when they hold and the paths of the start
// are there (bringUpPathsLocked). False means the start
// failed. ProcessService has its own (startExecConditionLocked), for its
// env-generator.
//
// An exec-condition runs a command, for up to execConditionTimeout: with one
// the predicates are evaluated off the lock, as a state hook, the service
// STARTING meanwhile; a stop ends it, killing the command. Without one the
// start goes on here and now. Caller holds queueMu.
func (sr *ServiceRecord) bringUpPredicatesLocked(rest func() bool) bool {
	if !sr.hasExecCondition() {
		outcome, reason := sr.CheckPredicates()
		return sr.predicatesDone(outcome, reason, rest)
	}
	preds, named := sr.predicates, sr.nameAnswers
	res := make([]predResult, len(preds))
	if sr.startHookLocked(hookExecCondition,
		func(ctx context.Context) func() error {
			hp, _ := sr.self.(hookCmdPreparer)
			var prep func(*exec.Cmd)
			if !execConditionsAnswered(preds, named) { // it reads the env-file
				prep = preparedHookCmd(hp)
			}
			eval := predicateEval{limit: pathCheckTimeout}
			return func() error {
				ctx := withHooksOf(ctx, sr)
				for i, p := range preds {
					if r, ok := named[i]; ok {
						res[i] = r
					} else if p.Kind != PredServiceStarted && ctx.Err() == nil {
						res[i] = eval.evaluate(ctx, p, prep)
					}
				}
				return nil
			}
		},
		func(_ error, cancelled bool) {
			sr.hookGoesOnLocked(func() bool {
				if cancelled {
					// With no stop asked for: the shutdown's final kill.
					sr.services.logger.Error("Service '%s': exec-condition ended", sr.serviceName)
					return false
				}
				for i, p := range preds {
					if p.Kind == PredServiceStarted {
						res[i].ok, res[i].why = sr.checkServiceStarted(p)
					}
				}
				outcome, reason := combinePredicates(preds, res)
				return sr.predicatesDone(outcome, reason, rest)
			})
		}) {
		return true
	}
	sr.services.logger.Error("Service '%s': start while a hook of it still runs", sr.serviceName)
	return false
}

// predicatesDone is BringUp from the verdict on. Caller holds queueMu.
func (sr *ServiceRecord) predicatesDone(outcome PredicateOutcome, reason string, rest func() bool) bool {
	switch outcome {
	case PredFailed:
		sr.services.logger.Error("Service '%s': %s", sr.serviceName, reason)
		return false
	case PredSkip:
		sr.services.logger.Info("Service '%s': skipped (%s)", sr.serviceName, reason)
		sr.markSkippedStartReason(reason)
		return true
	}
	return sr.bringUpPathsLocked(rest)
}

// preparedHookCmd is prepareExecCondition with what p gives a command, its
// environment above all, taken now, under queueMu: the function it returns
// needs no lock.
func preparedHookCmd(p hookCmdPreparer) func(*exec.Cmd) {
	if p == nil {
		return nil
	}
	var as exec.Cmd
	p.prepareHookCmdLocked(&as)
	return prepareExecCondition(hookCmdCopy{&as})
}

// hookCmdCopy prepares a command as as is.
type hookCmdCopy struct{ as *exec.Cmd }

func (c hookCmdCopy) prepareHookCmdLocked(cmd *exec.Cmd) {
	cmd.Dir, cmd.Env = c.as.Dir, c.as.Env
	if c.as.SysProcAttr != nil {
		if cmd.SysProcAttr == nil {
			cmd.SysProcAttr = &syscall.SysProcAttr{}
		}
		cmd.SysProcAttr.Credential = c.as.SysProcAttr.Credential
	}
}
