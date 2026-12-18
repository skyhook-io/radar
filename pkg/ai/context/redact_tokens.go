package context

import (
	"regexp"
	"strings"
)

// providerTokenPatterns match the tokens of providers that start them with
// a fixed prefix, or mark them with a fixed part, so one is recognized with
// no key name beside it. Each is the provider's documented format. To add a
// provider, add its pattern here and an example to TestProviderTokens.
var providerTokenPatterns = []secretPattern{
	// Secret stores and identity.
	// HashiCorp Vault service, batch and recovery tokens. In lower case, a
	// service's DNS name (hvs.production-observability.svc.cluster.local).
	keep(newTokenPattern(`hv[sbr]\.[A-Za-z0-9_-]{24,}`, "hvs.", "hvb.", "hvr."), `^hv[sbr]\.[a-z0-9-]+$`),
	newTokenPattern(`[A-Za-z0-9]{14}\.atlasv1\.[A-Za-z0-9_=-]{60,70}`, ".atlasv1."),                                           // Terraform Cloud
	newTokenPattern(`dp\.(?:pt|ct|sa|scim|audit)\.[A-Za-z0-9]{40,44}`, "dp.pt.", "dp.ct.", "dp.sa.", "dp.scim.", "dp.audit."), // Doppler
	newTokenPattern(`dp\.st\.(?:[a-z0-9_-]+\.)?[A-Za-z0-9]{40,44}`, "dp.st."),                                                 // Doppler service tokens, which may name their config
	newTokenPattern(`ops_eyJ[A-Za-z0-9+/_-]{100,}={0,2}`, "ops_eyJ"),                                                          // 1Password service accounts
	newTokenPattern(`A3(?:-[A-Z0-9]{5,6}){6}`, "A3-"),                                                                         // 1Password secret keys
	newTokenPattern(`AGE-SECRET-KEY-1[0-9A-Z]{58}`, "AGE-SECRET-KEY-1"),                                                       // age

	// Clouds and hosting.
	newTokenPattern(`sha256~[A-Za-z0-9_-]{43}`, "sha256~"),                   // OpenShift users
	newTokenPattern(`[A-Za-z0-9_~.-]{3}[0-9]Q~[A-Za-z0-9_~.-]{31,34}`, "Q~"), // Azure AD client secrets
	newTokenPattern(`ABSK[A-Za-z0-9+/]{109,269}={0,2}`, "ABSK"),              // Amazon Bedrock, long-lived
	// Amazon Bedrock, short-lived: the base64 of a signed URL. Its fixed
	// start alone, as docs print it, is no key.
	newTokenPattern(`bedrock-api-key-YmVkcm9jay5hbWF6b25hd3MuY29t[A-Za-z0-9+/]+={0,2}`, "bedrock-api-key-"),
	newTokenPattern(`do[opr]_v1_[a-f0-9]{64}`, "doo_v1_", "dop_v1_", "dor_v1_"),          // DigitalOcean
	newTokenPattern(`LTAI[A-Za-z0-9]{20}`, "LTAI"),                                       // Alibaba Cloud access key IDs
	newTokenPattern(`v1\.0-[a-f0-9]{24}-[a-f0-9]{146}`, "v1.0-"),                         // Cloudflare origin CA
	newTokenPattern(`HRKU-[A-Za-z0-9_-]{60}`, "HRKU-"),                                   // Heroku
	newTokenPattern(`fo1_[A-Za-z0-9_-]{43}`, "fo1_"),                                     // Fly.io
	newTokenPattern(`fm(?:1[ar]|2)_[A-Za-z0-9+/]{100,}={0,3}`, "fm1a_", "fm1r_", "fm2_"), // Fly.io macaroons
	keepNames(newTokenPattern(`tk-us-[A-Za-z0-9_-]{48}`, "tk-us-")),                      // Scalingo

	// Build, deploy and packages.
	newTokenPattern(`pul-[a-f0-9]{40}`, "pul-"),                                         // Pulumi
	newTokenPattern(`AKCp[A-Za-z0-9]{69}`, "AKCp"),                                      // Artifactory
	newTokenPattern(`pat\.[A-Za-z0-9_-]{22}\.[A-Za-z0-9]{24}\.[A-Za-z0-9]{20}`, "pat."), // Harness personal
	newTokenPattern(`sat\.[A-Za-z0-9_-]{22}\.[A-Za-z0-9]{24}\.[A-Za-z0-9]{20}`, "sat."), // Harness service accounts
	newTokenPattern(`pn[ub]_[A-Za-z0-9]{36}`, "pnu_", "pnb_"),                           // Prefect
	newTokenPattern(`pypi-AgE[A-Za-z0-9_-]{60,}`, "pypi-AgE"),                           // PyPI
	newTokenPattern(`rubygems_[a-f0-9]{48}`, "rubygems_"),                               // RubyGems
	newTokenPattern(`CLOJARS_[A-Za-z0-9]{60}`, "CLOJARS_"),                              // Clojars
	newTokenPattern(`GR1348941[A-Za-z0-9_-]{20}`, "GR1348941"),                          // GitLab runner registration
	// Infracost. In hex of one case, a file's content hash
	// (/assets/ico-9f86d081884c7d659a2feaa0c55ad015.svg): a key mixes cases.
	keep(newTokenPattern(`ico-[A-Za-z0-9]{32}`, "ico-"), `^ico-(?:[0-9a-f]+|[0-9A-F]+)$`),

	// Monitoring.
	newTokenPattern(`glc_[A-Za-z0-9+/]{32,}={0,3}`, "glc_"),                               // Grafana Cloud
	newTokenPattern(`glsa_[A-Za-z0-9]{32}_[A-Fa-f0-9]{8}`, "glsa_"),                       // Grafana service accounts
	newTokenPattern(`dt0c01\.[A-Za-z0-9]{24}\.[A-Za-z0-9]{64}`, "dt0c01."),                // Dynatrace
	newTokenPattern(`sntrys_eyJ[A-Za-z0-9+/]{20,}={0,2}_[A-Za-z0-9+/]{43}`, "sntrys_eyJ"), // Sentry organizations
	newTokenPattern(`sntry[a-z]_[a-f0-9]{64}`, "sntry"),                                   // Sentry users and integrations

	// Data and AI.
	newTokenPattern(`dapi[a-f0-9]{32}(?:-[0-9])?`, "dapi"),                       // Databricks
	newTokenPattern(`pscale_(?:tkn|pw|oauth)_[A-Za-z0-9_=.-]{32,64}`, "pscale_"), // PlanetScale
	newTokenPattern(`pplx-[A-Za-z0-9]{48}`, "pplx-"),                             // Perplexity
	// Hugging Face. CamelCase or a single case is a code identifier
	// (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); 34 random letters are that by
	// about 2 in 10,000.
	keep(newTokenPattern(`hf_[A-Za-z0-9]{34}`, "hf_"), codeNamePattern),
	keep(newTokenPattern(`api_org_[A-Za-z0-9]{34}`, "api_org_"), codeNamePattern),

	// Business tools.
	newTokenPattern(`xoxe(?:\.xox[bp])?-[0-9]-[A-Za-z0-9-]{100,}`, "xoxe"),                        // Slack configuration and refresh tokens
	newTokenPattern(`shp(?:at|ca|pa|ss)_[A-Fa-f0-9]{32}`, "shpat_", "shpca_", "shppa_", "shpss_"), // Shopify
	newTokenPattern(`PMAK-[A-Fa-f0-9]{24}-[A-Fa-f0-9]{34}`, "PMAK-"),                              // Postman
	newTokenPattern(`lin_api_[A-Za-z0-9]{40}`, "lin_api_"),                                        // Linear
	newTokenPattern(`ntn_[0-9]{11}[A-Za-z0-9]{35}`, "ntn_"),                                       // Notion
	newTokenPattern(`pat[A-Za-z0-9]{14}\.[a-f0-9]{64}`, "pat"),                                    // Airtable
	newTokenPattern(`xkeysib-[a-f0-9]{64}-[A-Za-z0-9]{16}`, "xkeysib-"),                           // Brevo
	newTokenPattern(`p8e-[A-Za-z0-9]{32}`, "p8e-"),                                                // Adobe
	newTokenPattern(`fio-u-[A-Za-z0-9_=-]{64}`, "fio-u-"),                                         // Frame.io
	newTokenPattern(`rdme_[a-z0-9]{70}`, "rdme_"),                                                 // ReadMe
	newTokenPattern(`[A-Za-z0-9]{6}_[A-Za-z0-9]{29}_mmk`, "_mmk"),                                 // MaxMind
	newTokenPattern(`EAA[MC][A-Za-z0-9]{100,}`, "EAAM", "EAAC"),                                   // Facebook pages

	// Payments and shipping.
	// Square access tokens. In upper-case hex, a digest.
	keep(newTokenPattern(`EAAA[A-Za-z0-9_-]{60}`, "EAAA"), `^[0-9A-F]+$`),
	newTokenPattern(`sq0(?:atp|csp)-[A-Za-z0-9_-]{22,60}`, "sq0atp-", "sq0csp-"), // Square tokens and application secrets
	newTokenPattern(`FLWSECK(?:_TEST)?-[A-Za-z0-9]{12,40}(?:-X)?`, "FLWSECK"),    // Flutterwave
	newTokenPattern(`EZ[AT]K[A-Za-z0-9]{54}`, "EZAK", "EZTK"),                    // EasyPost
	newTokenPattern(`shippo_(?:live|test)_[a-fA-F0-9]{40}`, "shippo_"),           // Shippo
	newTokenPattern(`duffel_(?:live|test)_[A-Za-z0-9_=-]{43}`, "duffel_"),        // Duffel
}

// codeNamePattern matches a prefixed CamelCase or single-case name.
const codeNamePattern = `^(?:hf|api_org)_(?:(?:[A-Z][a-z]+)+|[a-z]+|[A-Z]+)$`

// newTokenPattern is a pattern for a whole token: it redacts what expr
// matches where a token can start (tokenStart), unless more of a word
// follows. expr has no groups of its own, and starts with the token's fixed
// prefix if it has one: an alternation there counts as none.
func newTokenPattern(expr string, literals ...string) secretPattern {
	start, bare := tokenStart, regexp.MustCompile(expr)
	prefix, _ := bare.LiteralPrefix()
	// A '\' can only start a JSON escape before one of these letters.
	if prefix != "" && !strings.ContainsRune("bfnrtu", rune(prefix[0])) {
		start = tokenStartAfterBackslash
	}
	p := newSecretPattern(start+`(`+expr+`)`, literals...)
	p.wholeToken = true
	if prefix != "" {
		p.bare = bare
	}
	return p
}

// keep makes p leave a token that matches expr.
func keep(p secretPattern, expr string) secretPattern {
	p.allow = []*regexp.Regexp{regexp.MustCompile(expr)}
	return p
}

// keepNames makes p leave a Kubernetes name: lower case and digits in three
// or more '-'-separated parts (tk-us-east-1-prod-runner-674cd5984f-xk2p9).
func keepNames(p secretPattern) secretPattern {
	return keep(p, `^[a-z0-9]+(?:-[a-z0-9]+){2,}$`)
}
