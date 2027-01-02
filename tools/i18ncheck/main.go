// Command i18ncheck verifies the completeness of the DE and EN texts and
// refuses hard-coded unit literals (SPEC-0013 D15–D18, D25(18),
// D26; SPEC-0014 D40). It complements `pnpm i18n:check` (current and
// complete lingui catalogs) with the generator checks of D18:
//
//   - every errors.yaml code has a text in the keyed error catalog
//     (web/app/src/lib/problem-messages.ts), present and translated with
//     the same placeholders in every locale's PO catalog;
//   - every NotificationKind and SystemBannerKind of the OpenAPI contract
//     has a text in web/app/src/lib/notification-messages.ts (objects
//     notificationMessages and systemBannerMessages), translated likewise,
//     whose placeholders are params of that kind (the tables of
//     internal/panel/notifications);
//   - every permission of permissions.yaml has description_en and
//     description_de;
//   - every mail template exists in every locale (subject, text, HTML)
//     with the same placeholders per define; the machine-translated
//     locales may lack some, but what they have fits the English one;
//   - German copy uses the formal "Sie" (SPEC-0009 D81);
//   - catalogs, mail templates, the string literals of Go and TypeScript
//     sources and the JSX text of .tsx files carry no unit, binary (KiB,
//     MiB, …) or decimal (kB, MB, …), outside
//     tools/i18ncheck/allowlist.txt: sizes come from internal/shared/units
//     or web/app/src/lib/format.ts, which follow app.units.
//
// A missing translation fails here, in CI, instead of falling back at
// runtime. Exit status: 0 clean, 1 findings, 2 a source could not be read.
//
// Usage: go run ./tools/i18ncheck [-root .]
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/halvo/halvo/internal/panel/i18n"
	"github.com/halvo/halvo/internal/panel/mail"
	"github.com/halvo/halvo/internal/panel/notifications"
)

// DefaultConfig is the repository layout.
func DefaultConfig(root string) Config {
	maintained := []string{"en", "de"}
	catalogs := map[string]string{}
	for _, l := range i18n.Locales {
		catalogs[l] = "web/app/src/locales/" + i18n.Directory(l) + "/messages.po"
	}
	return Config{
		Root:    root,
		Locales: maintained,
		Community: slices.DeleteFunc(slices.Clone(i18n.Locales), func(l string) bool {
			return slices.Contains(maintained, l)
		}),
		Catalogs:             catalogs,
		Errors:               "contracts/errors.yaml",
		Permissions:          "contracts/permissions.yaml",
		OpenAPI:              "contracts/openapi/panel.yaml",
		ErrorMessages:        Keyed{File: "web/app/src/lib/problem-messages.ts", Object: "messages"},
		NotificationMessages: Keyed{File: "web/app/src/lib/notification-messages.ts", Object: "notificationMessages"},
		BannerMessages:       Keyed{File: "web/app/src/lib/notification-messages.ts", Object: "systemBannerMessages"},
		NotificationParams:   NotificationParams,
		BannerParams:         BannerParams,
		MailTemplates:        "internal/panel/i18n",
		MailTemplateNames:    MailTemplates,
		Allowlist:            "tools/i18ncheck/allowlist.txt",
		GoRoots:              []string{"cmd", "internal"},
		TSRoots:              []string{"web/app/src"},
	}
}

// MailTemplates are the built-in mail templates of internal/panel/mail:
// SPEC-0008 D14, the SPEC-0009 D77 auth and security mails from
// email_mfa_code to email_change_notice and SPEC-0011's
// transfer_finished (SPEC-0013 D30(5)).
var MailTemplates = mail.Templates

// NotificationParams and BannerParams are the params the panel writes per
// kind (internal/panel/notifications, which refuses or drops any other
// key); a catalog text may use these placeholders only.
var (
	NotificationParams = func() map[string][]string {
		out := map[string][]string{}
		for k, v := range notifications.KindParams {
			out[string(k)] = v
		}
		return out
	}()
	BannerParams = notifications.SystemBannerParams
)

func main() { os.Exit(cli(os.Args[1:], os.Stdout, os.Stderr, DefaultConfig)) }

func cli(args []string, stdout, stderr io.Writer, config func(root string) Config) int {
	fs := flag.NewFlagSet("i18ncheck", flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("root", ".", "repository root")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		_, _ = fmt.Fprintln(stderr, "usage: i18ncheck [-root dir]")
		return 2
	}
	findings, err := Check(config(*root))
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 2
	}
	for _, f := range findings {
		_, _ = fmt.Fprintln(stdout, f)
	}
	if len(findings) > 0 {
		_, _ = fmt.Fprintf(stderr, "i18ncheck: %d findings\n", len(findings))
		return 1
	}
	_, _ = fmt.Fprintln(stdout, "i18ncheck: DE and EN texts complete, no unit literals")
	return 0
}
