package tool

import (
	"errors"
	"fmt"
	"strings"
)

func (p *terminalPolicy) checkWriteArgs(args []string, current string) error {
	for _, arg := range args {
		if err := p.checkWriteArg(arg, current); err != nil {
			return err
		}
	}
	return nil
}

func (p *terminalPolicy) checkCopyArgs(name string, args []string, current string) error {
	targetDir := ""
	for index := 0; index < len(args); index++ {
		arg := args[index]
		if (arg == "-t" || arg == "--target-directory") && index+1 < len(args) {
			targetDir = args[index+1]
			index++
			continue
		}
		if strings.HasPrefix(arg, "--target-directory=") {
			targetDir = strings.TrimPrefix(arg, "--target-directory=")
		}
	}
	if targetDir != "" {
		if err := p.checkWrite(targetDir, current); err != nil {
			return err
		}
	}
	paths := make([]string, 0, len(args))
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") || (targetDir != "" && arg == targetDir) {
			continue
		}
		paths = append(paths, arg)
	}
	if len(paths) == 0 {
		return nil
	}
	last := paths[len(paths)-1]
	if err := p.checkWrite(last, current); err != nil {
		return err
	}
	for _, path := range paths[:len(paths)-1] {
		if name == "rsync" {
			if err := p.checkRead(path, current); err != nil {
				return err
			}
			continue
		}
		if err := p.checkRead(path, current); err != nil {
			return err
		}
	}
	return nil
}

func (p *terminalPolicy) checkLink(args []string, current string) error {
	targetDir := ""
	paths := make([]string, 0, len(args))
	for index := 0; index < len(args); index++ {
		arg := args[index]
		switch {
		case (arg == "-t" || arg == "--target-directory") && index+1 < len(args):
			targetDir = args[index+1]
			index++
		case strings.HasPrefix(arg, "--target-directory="):
			targetDir = strings.TrimPrefix(arg, "--target-directory=")
		case strings.HasPrefix(arg, "-"):
			continue
		default:
			paths = append(paths, arg)
		}
	}
	if len(paths) == 0 {
		return nil
	}
	sources := paths[:len(paths)-1]
	if targetDir != "" {
		if err := p.checkWrite(targetDir, current); err != nil {
			return err
		}
		sources = paths
	} else if err := p.checkWrite(paths[len(paths)-1], current); err != nil {
		return err
	}
	for _, source := range sources {
		resolved, err := p.resolvePath(current, source)
		if err != nil {
			return err
		}
		if !within(p.root, resolved) {
			return fmt.Errorf("ln source %q is outside the workspace", source)
		}
		if p.isSensitive(resolved) {
			return fmt.Errorf("ln source %q is sensitive", source)
		}
	}
	return nil
}

func (p *terminalPolicy) checkDD(args []string, current string) error {
	for _, arg := range args {
		switch {
		case strings.HasPrefix(arg, "of="):
			if err := p.checkWrite(strings.TrimPrefix(arg, "of="), current); err != nil {
				return err
			}
		case strings.HasPrefix(arg, "if="):
			if err := p.checkRead(strings.TrimPrefix(arg, "if="), current); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p *terminalPolicy) checkFind(args []string, current string) error {
	roots := make([]string, 0, 2)
	expression := len(args)
	for index, arg := range args {
		if arg == "!" || arg == "(" || strings.HasPrefix(arg, "-") {
			expression = index
			break
		}
		roots = append(roots, arg)
	}
	if len(roots) == 0 {
		roots = []string{"."}
	}
	for _, root := range roots {
		if err := p.checkRead(root, current); err != nil {
			return err
		}
	}
	for index := expression; index < len(args); index++ {
		switch args[index] {
		case "-exec", "-execdir", "-ok", "-okdir":
			return errors.New("find may not execute commands")
		case "-delete":
			for _, root := range roots {
				if err := p.checkWrite(root, current); err != nil {
					return err
				}
			}
		case "-fprint", "-fprint0", "-fprintf", "-fls":
			if index+1 >= len(args) {
				return fmt.Errorf("%s is missing a file", args[index])
			}
			if err := p.checkWrite(args[index+1], current); err != nil {
				return err
			}
			index++
		}
	}
	return nil
}

func (p *terminalPolicy) checkGit(args []string, current string) error {
	sub := ""
	for index := 0; index < len(args); index++ {
		arg := args[index]
		switch {
		case arg == "-c" || arg == "--config-env" || strings.HasPrefix(arg, "--config-env="):
			return errors.New("git config overrides are not allowed")
		case arg == "--exec-path" || strings.HasPrefix(arg, "--exec-path="):
			return errors.New("git exec path overrides are not allowed")
		case arg == "--upload-pack" || strings.HasPrefix(arg, "--upload-pack="):
			return errors.New("git upload-pack overrides are not allowed")
		case arg == "-C" || arg == "--git-dir" || arg == "--work-tree":
			if index+1 >= len(args) {
				return fmt.Errorf("%s is missing a path", arg)
			}
			if err := p.checkWrite(args[index+1], current); err != nil {
				return err
			}
			index++
		case strings.HasPrefix(arg, "--git-dir="), strings.HasPrefix(arg, "--work-tree="):
			value := arg[strings.IndexByte(arg, '=')+1:]
			if err := p.checkWrite(value, current); err != nil {
				return err
			}
		case sub == "" && !strings.HasPrefix(arg, "-"):
			sub = arg
		}
	}
	switch sub {
	case "config":
		for _, arg := range args {
			if arg == "--global" || arg == "--system" {
				return errors.New("git config may only change repository-local settings")
			}
			lower := strings.ToLower(arg)
			for _, key := range []string{"alias.", "core.pager", "core.editor", "core.sshcommand", "core.hookspath", "sequence.editor", "diff.external", "credential."} {
				if strings.HasPrefix(lower, key) {
					return fmt.Errorf("git config key %q is not allowed", arg)
				}
			}
		}
	case "credential", "credential-store", "credential-cache":
		return errors.New("git credential helpers are not allowed")
	case "clone":
		if len(args) > 0 {
			if err := p.checkWrite(args[len(args)-1], current); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p *terminalPolicy) checkGo(args []string, current string) error {
	for index := 0; index < len(args); index++ {
		arg := args[index]
		switch {
		case arg == "env" && index+1 < len(args) && (args[index+1] == "-w" || args[index+1] == "-u"):
			return errors.New("go env -w/-u may not change persistent configuration")
		case arg == "-exec" || arg == "-toolexec" || strings.HasPrefix(arg, "-exec=") || strings.HasPrefix(arg, "-toolexec="):
			return errors.New("go tool execution overrides are not allowed")
		case arg == "-o" || arg == "-coverprofile" || arg == "-cpuprofile" || arg == "-memprofile" || arg == "-trace" || arg == "-output":
			if index+1 >= len(args) {
				return fmt.Errorf("%s is missing a path", arg)
			}
			if err := p.checkWrite(args[index+1], current); err != nil {
				return err
			}
			index++
		case strings.HasPrefix(arg, "-coverprofile="), strings.HasPrefix(arg, "-cpuprofile="),
			strings.HasPrefix(arg, "-memprofile="), strings.HasPrefix(arg, "-trace="),
			strings.HasPrefix(arg, "-output="), strings.HasPrefix(arg, "-o="):
			if err := p.checkWrite(arg[strings.IndexByte(arg, '=')+1:], current); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p *terminalPolicy) checkMake(args []string, current string) error {
	for index := 0; index < len(args); index++ {
		switch args[index] {
		case "-C", "--directory":
			if index+1 >= len(args) {
				return errors.New("make -C is missing a directory")
			}
			if err := p.checkWrite(args[index+1], current); err != nil {
				return err
			}
			index++
		case "-f", "--file", "--makefile":
			if index+1 >= len(args) {
				return errors.New("make -f is missing a file")
			}
			if err := p.checkRead(args[index+1], current); err != nil {
				return err
			}
			index++
		}
	}
	return nil
}

func (p *terminalPolicy) checkPackageManager(name string, args []string, current string) error {
	for index := 0; index < len(args); index++ {
		arg := args[index]
		switch {
		case arg == "publish" || arg == "login" || arg == "adduser" || arg == "token":
			return fmt.Errorf("%s %s is not allowed", name, arg)
		case arg == "-g" || arg == "--global":
			return fmt.Errorf("%s global installs are not allowed", name)
		case arg == "config" && index+1 < len(args) && (args[index+1] == "set" || args[index+1] == "delete"):
			return fmt.Errorf("%s config changes are not allowed", name)
		case arg == "--prefix":
			if index+1 >= len(args) {
				return fmt.Errorf("%s --prefix is missing a path", name)
			}
			if err := p.checkWrite(args[index+1], current); err != nil {
				return err
			}
			index++
		case strings.HasPrefix(arg, "--prefix="):
			if err := p.checkWrite(arg[strings.IndexByte(arg, '=')+1:], current); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p *terminalPolicy) checkInterpreter(name string, args []string, current string) error {
	evalPrefixes := map[string][]string{
		"python":  {"-c"},
		"python3": {"-c"},
		"perl":    {"-e", "-E"},
		"ruby":    {"-e"},
		"node":    {"-e", "--eval"},
		"php":     {"-r"},
	}[name]
	for _, arg := range args {
		for _, prefix := range evalPrefixes {
			if strings.HasPrefix(arg, prefix) {
				return fmt.Errorf("%s inline code is not allowed", name)
			}
		}
		if !strings.HasPrefix(arg, "-") {
			if err := p.checkRead(arg, current); err != nil {
				return err
			}
		}
	}
	return nil
}
