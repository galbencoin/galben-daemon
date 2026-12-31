package daemon

import (
	"errors"
	"flag"
	"path/filepath"
	"reflect"
	"strings"

	"galben.org/daemon/internal/logging"
	"galben.org/node"
	"galben.org/rpc"
)

// codeArguments is the code of a usage error that belongs to no single setting.
const codeArguments = "invalid_arguments"

// settingError is a modeError about one setting. A client can use the field, the
// code and the limit instead of the text.
type settingError struct {
	modeError
	field *node.FieldError
}

// Unwrap returns the typed description.
func (e settingError) Unwrap() error { return e.field }

// invalidSetting describes a setting that does not belong to node.Config.
func invalidSetting(field, code, limit, message string) error {
	return settingError{modeError(message), &node.FieldError{Field: field, Code: code, Limit: limit, Message: message}}
}

// flagError names the setting whose value could not be parsed. The error of the
// flag package contains the value, so it must not reach the log.
func flagError(f *flag.FlagSet, a *arguments, err error) error {
	// The text differs for the flags without an argument.
	_, rest, found := cutLast(err.Error(), `" for `)
	name, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(rest, "flag "), "-"), ":")
	if !found {
		if name, found = strings.CutPrefix(err.Error(), "flag needs an argument: -"); !found {
			return err
		}
	}
	option := f.Lookup(name)
	if option == nil {
		return err
	}
	return &node.FieldError{Field: settingName(option, a), Code: node.CodeInvalid, Message: "invalid value"}
}

// cutLast is strings.Cut with the last separator.
func cutLast(s, separator string) (before, after string, found bool) {
	if i := strings.LastIndex(s, separator); i >= 0 {
		return s[:i], s[i+len(separator):], true
	}
	return s, "", false
}

// settingName returns the path of the setting that a flag changes, such as
// P2P.Port. It is the same one as in the output of --print-config.
func settingName(option *flag.Flag, a *arguments) string {
	// The value of a standard flag is a pointer to the variable itself.
	target := reflect.ValueOf(option.Value)
	var find func(prefix string, v reflect.Value) string
	find = func(prefix string, v reflect.Value) string {
		for i := range v.NumField() {
			f, name := v.Field(i), prefix+v.Type().Field(i).Name
			if f.Kind() == reflect.Struct {
				inner := name + "."
				if v.Type().Field(i).Anonymous {
					inner = prefix
				}
				if found := find(inner, f); found != "" {
					return found
				}
			} else if target.Kind() == reflect.Pointer && f.Addr().Pointer() == target.Pointer() {
				return name
			}
		}
		return ""
	}
	for _, group := range []struct {
		prefix string
		values any
	}{{"", &a.config}, {"", &a.logs}, {"TestnetConsensus.", a.consensus}, {"TestnetRules.", a.rules}} {
		if v := reflect.ValueOf(group.values); !v.IsNil() {
			if name := find(group.prefix, v.Elem()); name != "" {
				return name
			}
		}
	}
	// The other names only differ in their form.
	var name strings.Builder
	for _, word := range strings.Split(option.Name, "-") {
		if word == "rpc" {
			word = "RPC"
		}
		name.WriteString(strings.ToUpper(word[:1]) + word[1:])
	}
	return name.String()
}

// knownErrors lists the texts of other modules that are safe to log, with the
// setting that each one describes.
var knownErrors = map[string]string{
	"invalid minimum block interval":                               "TestnetRules.MinimumBlockInterval",
	"invalid ASR window":                                           "TestnetRules.ASRWindow",
	"invalid stake activation height":                              "TestnetRules.StakeActivationHeight",
	"invalid stake lock duration":                                  "TestnetRules.StakeLockBlocks",
	"invalid block reconstruction timeout":                         "TestnetRules.BlockReconstructionTimeoutSeconds",
	"invalid maximum block size":                                   "TestnetRules.MaxBlockSize",
	"invalid maximum transactions per block":                       "TestnetRules.MaxTransactionsPerBlock",
	"invalid maximum recipients per transaction":                   "TestnetRules.MaxRecipientsPerTransaction",
	"invalid difficulty parameters":                                "TestnetConsensus",
	"P2P mDNS is available only in testnet":                        "P2PMDNS",
	"P2P mDNS is incompatible with local-only mode":                "P2PMDNS",
	"P2P mDNS requires a non-loopback listen address":              "P2PMDNS",
	"explicit P2P bootstrap is available only in testnet":          "P2PBootstrap",
	"P2P bootstrap requires a transport multiaddress and peer ID":  "P2PBootstrap",
	"local-only P2P bootstrap requires a literal loopback address": "P2PBootstrap",
	"invalid P2P bootstrap TCP or QUIC endpoint":                   "P2PBootstrap",
	"invalid P2P bootstrap peer ID":                                "P2PBootstrap",
	"P2P bootstrap exceeds the known peer limit":                   "P2PBootstrap",
	"local-only P2P requires a loopback listen address":            "P2P.ListenAddress",
	"P2P listen address must be an unscoped IPv4 or IPv6 literal":  "P2P.ListenAddress",
}

// usageError returns the message of an invalid command line and the attributes
// that identify its cause. Only known messages reach the log. Any other error
// could contain an argument with private data.
func usageError(a arguments, err error) (message string, attrs []any) {
	message = "Invalid arguments or configuration; see --help"
	var field *node.FieldError
	errors.As(err, &field)
	text := strings.TrimPrefix(err.Error(), "invalid configuration: ")
	var mode modeError
	var setting settingError
	switch {
	case logging.Validate(a.logLevel, a.logFormat) != nil:
		message = logging.Validate(a.logLevel, a.logFormat).Error()
		field = &node.FieldError{Field: "LogFormat", Code: node.CodeInvalid}
		if _, e := logging.Level(a.logLevel); e != nil {
			field.Field = "LogLevel"
		}
	case a.logs.Validate() != nil:
		message = a.logs.Validate().Error()
		field = &node.FieldError{Field: a.logs.InvalidField(), Code: node.CodeInvalid}
	case errors.As(err, &setting):
		message = setting.Error()
	case errors.As(err, &mode):
		message = mode.Error()
	case a.config.P2P.LocalOnly && node.CompiledNetwork() != "testnet":
		message = "Local-only P2P is available only in testnet"
		field = &node.FieldError{Field: "P2P.LocalOnly", Code: node.CodeTestnetOnly}
	case knownErrors[text] != "":
		message = text
		if field == nil {
			field = &node.FieldError{Field: knownErrors[text], Code: node.CodeInvalid}
		}
	case field != nil:
		message = "Invalid configuration"
	}
	if field == nil {
		return message, []any{"code", codeArguments}
	}
	attrs = []any{"field", field.Field, "code", field.Code}
	if field.Limit != "" {
		attrs = append(attrs, "limit", field.Limit)
	}
	return message, attrs
}

// networkDir returns the data directory of the compiled network, which has the
// same name as in the node. It is empty if the base directory is unknown.
func networkDir(c node.Config) string {
	if c.DataDir == "" {
		return ""
	}
	dir, err := filepath.Abs(c.DataDir)
	if err != nil {
		return ""
	}
	return filepath.Join(dir, node.CompiledNetwork())
}

// rpcDir returns the directory of --rpc-auto.
func rpcDir(c node.Config) string {
	if dir := networkDir(c); dir != "" {
		return filepath.Join(dir, "rpc")
	}
	return ""
}

// rpcFile returns the path of the connection file.
func rpcFile(c node.Config) string {
	if dir := rpcDir(c); dir != "" {
		return filepath.Join(dir, rpc.ConnectionFile)
	}
	return ""
}

// managedWalletDir returns the directory of the wallets managed by RPC.
func managedWalletDir(a arguments) string {
	if a.modes.walletDir != "" {
		if dir, err := filepath.Abs(a.modes.walletDir); err == nil {
			return dir
		}
		return a.modes.walletDir
	}
	if dir := networkDir(a.config); dir != "" {
		return filepath.Join(dir, "wallets")
	}
	return ""
}
