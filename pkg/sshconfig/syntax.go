package sshconfig

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

func validText(value string) error {
	if !utf8.ValidString(value) {
		return errors.New("invalid UTF-8")
	}
	for _, char := range value {
		if unicode.IsControl(char) || unicode.Is(unicode.Cf, char) {
			return errors.New("control or formatting character is not allowed")
		}
	}
	return nil
}

func validLine(line string) error {
	if len(line) > maxLineBytes {
		return fmt.Errorf("line exceeds %d bytes", maxLineBytes)
	}
	if !utf8.ValidString(line) {
		return errors.New("invalid UTF-8")
	}
	for _, char := range line {
		if char != '\t' && (unicode.IsControl(char) || unicode.Is(unicode.Cf, char)) {
			return errors.New("control or formatting character is not allowed")
		}
	}
	return nil
}

func validAlias(alias string) error {
	if alias == "" || len(alias) > maxTokenBytes {
		return errors.New("alias is empty or too long")
	}
	if err := validText(alias); err != nil {
		return err
	}
	if strings.HasPrefix(alias, "-") || strings.ContainsAny(alias, "!*?,/@\\\"'`;$|&<>(){}%#=") {
		return errors.New("alias contains unsupported hostname characters")
	}
	for _, char := range alias {
		if unicode.IsSpace(char) {
			return errors.New("whitespace is not allowed in an alias")
		}
	}
	return nil
}

const initialArgumentCapacity = 4

type parsedLine struct {
	key  string
	args []string
}

type lexedToken struct {
	value string
	next  int
}

func lexLine(line string) (parsedLine, error) {
	line = strings.TrimSuffix(line, "\r")
	if err := validLine(line); err != nil {
		return parsedLine{}, err
	}
	line = strings.TrimLeft(line, " \t")
	if line == "" || line[0] == '#' {
		return parsedLine{}, nil
	}
	end := strings.IndexAny(line, " \t=")
	if end < 0 {
		return parsedLine{}, errors.New("directive has no value")
	}
	key := strings.ToLower(line[:end])
	if !validKeyword(key) {
		return parsedLine{}, errors.New("invalid directive keyword")
	}
	rest := strings.TrimLeft(line[end:], " \t")
	if strings.HasPrefix(rest, "=") {
		rest = strings.TrimLeft(rest[1:], " \t")
		if strings.HasPrefix(rest, "=") {
			return parsedLine{}, errors.New("directive accepts exactly one separating equals sign")
		}
	}
	args, err := lexValues(rest)
	if err != nil {
		return parsedLine{}, err
	}
	if len(args) == 0 {
		return parsedLine{}, errors.New("directive has no value")
	}
	return parsedLine{key: key, args: args}, nil
}

func validKeyword(key string) bool {
	if key == "" || len(key) > maxTokenBytes {
		return false
	}
	for index, char := range key {
		if (char < 'a' || char > 'z') && (index == 0 || char < '0' || char > '9') {
			return false
		}
	}
	return true
}

// lexValues splits arguments as OpenSSH's argv_split does: "#" starts a
// comment only at the start of a word; single and double quotes group text
// and are removed; a backslash escapes a quote, a backslash, or, outside
// quotes, a space, and stays literal before any other character.
func lexValues(line string) ([]string, error) {
	args := make([]string, 0, initialArgumentCapacity)
	for index := 0; index < len(line); {
		if line[index] == ' ' || line[index] == '\t' {
			index++
			continue
		}
		if line[index] == '#' {
			break
		}
		if len(args) == maxTokens {
			return nil, fmt.Errorf("directive exceeds %d tokens", maxTokens)
		}
		token, err := lexToken(line, index)
		if err != nil {
			return nil, err
		}
		if textErr := validText(token.value); textErr != nil {
			return nil, textErr
		}
		args = append(args, token.value)
		index = token.next
	}
	return args, nil
}

func lexToken(line string, index int) (lexedToken, error) {
	var value strings.Builder
	var quote byte
	for ; index < len(line); index++ {
		char := line[index]
		switch {
		case char == '\\' && index+1 == len(line):
			// OpenSSH keeps a trailing backslash; refuse the likely truncated line instead.
			return lexedToken{}, errors.New("unterminated escape")
		case char == '\\' && escapable(line[index+1], quote):
			index++
			value.WriteByte(line[index])
		case quote == 0 && (char == ' ' || char == '\t'):
			return lexedToken{value: value.String(), next: index}, nil
		case quote == 0 && (char == '"' || char == '\''):
			quote = char
		case quote != 0 && char == quote:
			quote = 0
		default:
			value.WriteByte(char)
		}
		if value.Len() > maxTokenBytes {
			return lexedToken{}, fmt.Errorf("token exceeds %d bytes", maxTokenBytes)
		}
	}
	if quote != 0 {
		return lexedToken{}, errors.New("unterminated quote")
	}
	return lexedToken{value: value.String(), next: index}, nil
}

func escapable(next, quote byte) bool {
	return next == '\'' || next == '"' || next == '\\' || quote == 0 && next == ' '
}
