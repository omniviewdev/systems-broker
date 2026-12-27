package sshauth

import (
	"context"
	"errors"
	"strings"
	"sync"

	"golang.org/x/crypto/ssh"
)

const (
	maxPrompts            = 32
	maxPromptText         = 8 << 10
	maxAnswerBytes        = 4 << 10
	maxChallengeQuestions = 16
	maxChallengeRounds    = 8
	maxAuthAttempts       = 3
	authMethodCount       = 3
)

// PromptKind identifies the authentication input requested by SSH.
type PromptKind string

const (
	// Passphrase requests a private-key decryption passphrase.
	Passphrase PromptKind = "passphrase"
	// Password requests an SSH account password.
	Password PromptKind = "password"
	// Challenge requests one keyboard-interactive response, including MFA.
	Challenge PromptKind = "challenge"
)

// Prompt contains bounded text for presentation by the UI, not terminal output.
// Message may contain untrusted server text; the UI must render it safely.
// Target is the local label of the connection being authenticated, so a UI
// can tell the hops of one route apart. It comes from configuration, not the server.
type Prompt struct {
	Kind    PromptKind
	Title   string
	Message string
	Target  string
	Secret  bool
}

// Prompter supplies UI input. Ask must return promptly when ctx is canceled.
// Implementations must not log answers or read from standard input.
type Prompter interface {
	Ask(ctx context.Context, prompt Prompt) (string, error)
}

// Pauser stops a dial's time limit while a prompt waits for the user.
// Pause and Resume calls are paired and may nest.
type Pauser interface {
	Pause()
	Resume()
}

type promptBudget struct {
	prompter  Prompter
	target    string
	mutex     sync.Mutex
	remaining int
	rounds    int
}

// promptSession asks through a shared budget for one Build or one dial. Its
// context bounds every prompt, and a refused prompt fails the rest of the
// session instead of asking again with another method.
type promptSession struct {
	budget  *promptBudget
	ctx     context.Context
	pauser  Pauser
	mutex   sync.Mutex
	refused bool
}

func (p *promptSession) ask(prompt Prompt) (string, error) {
	if err := p.ctx.Err(); err != nil {
		return "", err
	}
	if err := p.reserve(&prompt); err != nil {
		return "", err
	}
	if p.pauser != nil {
		p.pauser.Pause()
	}
	answer, err := p.budget.prompter.Ask(p.ctx, prompt)
	if p.pauser != nil {
		p.pauser.Resume()
	}
	if canceled := p.ctx.Err(); canceled != nil {
		return "", canceled
	}
	if err != nil {
		p.mutex.Lock()
		p.refused = true
		p.mutex.Unlock()
		return "", errPromptRefused
	}
	if len(answer) > maxAnswerBytes || strings.ContainsRune(answer, '\x00') {
		return "", errors.New("sshauth: authentication answer exceeds the supported bounds")
	}

	return answer, nil
}

var errPromptRefused = errors.New("sshauth: authentication input was canceled or failed")

func (p *promptSession) reserve(prompt *Prompt) error {
	p.mutex.Lock()
	refused := p.refused
	p.mutex.Unlock()
	if refused {
		return errPromptRefused
	}
	return p.budget.reserve(prompt)
}

func (p *promptBudget) reserve(prompt *Prompt) error {
	p.mutex.Lock()
	defer p.mutex.Unlock()
	if p.prompter == nil {
		return errors.New("sshauth: this identity requires an interactive UI prompt")
	}
	if p.remaining == 0 {
		return errors.New("sshauth: authentication prompt limit reached")
	}
	prompt.Target = p.target
	if len(prompt.Title)+len(prompt.Message)+len(prompt.Target) > maxPromptText {
		return errors.New("sshauth: authentication prompt exceeds the supported bounds")
	}
	p.remaining--

	return nil
}

func (p *promptSession) challenge() ssh.KeyboardInteractiveChallenge {
	return func(name, instruction string, questions []string, echoes []bool) ([]string, error) {
		if err := p.ctx.Err(); err != nil {
			return nil, err
		}
		if err := p.budget.checkChallenge(name, instruction, questions, echoes); err != nil {
			return nil, err
		}
		answers := make([]string, len(questions))
		for index, question := range questions {
			answer, err := p.ask(Prompt{
				Kind:    Challenge,
				Title:   "SSH authentication",
				Message: challengeMessage(name, instruction, question),
				Secret:  !echoes[index],
			})
			if err != nil {
				clear(answers)
				return nil, err
			}
			answers[index] = answer
		}

		return answers, nil
	}
}

func (p *promptBudget) checkChallenge(name, instruction string, questions []string, echoes []bool) error {
	if len(questions) != len(echoes) || len(questions) > maxChallengeQuestions {
		return errors.New("sshauth: unsupported keyboard-interactive question count")
	}
	textBytes := len(name) + len(instruction)
	for _, question := range questions {
		textBytes += len(question)
	}
	if textBytes > maxPromptText-len("SSH authentication")-challengeSeparators-len(p.target) {
		return errors.New("sshauth: keyboard-interactive text exceeds the supported bounds")
	}
	p.mutex.Lock()
	defer p.mutex.Unlock()
	if p.rounds >= maxChallengeRounds || len(questions) > p.remaining {
		return errors.New("sshauth: keyboard-interactive prompt limit reached")
	}
	p.rounds++

	return nil
}

const challengeSeparators = 2

func challengeMessage(name, instruction, question string) string {
	parts := make([]string, 0, authMethodCount)
	for _, part := range []string{name, instruction, question} {
		if part != "" {
			parts = append(parts, part)
		}
	}

	return strings.Join(parts, "\n")
}
