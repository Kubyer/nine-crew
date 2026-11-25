package policy

import (
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Maker-Checker FSM states.
const (
	StateAllow            = "ALLOW"
	StatePendingHuman     = "PENDING_HUMAN"
	StateApprovedExecuted = "APPROVED_EXECUTED"
	StateHaltedSafe       = "HALTED_SAFE"
)

// Deterministic policy rules.
const (
	RuleAllow                 = "ALLOW"
	RuleSecretGuard           = "SECRET_GUARD"
	RulePromptInjection       = "PROMPT_INJECTION"
	RuleDestructiveCommand    = "DESTRUCTIVE_COMMAND"
	RuleForecastCircuitBreach = "FORECAST_CIRCUIT_BREAKER"
)

// ErrInvalidTransition is returned when a gate decision violates FSM state rules.
var ErrInvalidTransition = errors.New("invalid gate FSM transition")

// HookEvent models an incoming Kiro lifecycle event or tool proposal.
type HookEvent struct {
	Hook    string `json:"hook"`
	AgentID string `json:"agent_id"`
	Tool    string `json:"tool"`
	Action  string `json:"action"`
	Target  string `json:"target"`
	Command string `json:"command"`
	Payload string `json:"payload,omitempty"`
	Tokens  int    `json:"tokens"`
}

// EvalResult captures the deterministic policy decision (zero LLM calls).
type EvalResult struct {
	State           string  `json:"state"`
	Allowed         bool    `json:"allowed"`
	PolicyRule      string  `json:"policy_rule"`
	BlastRadius     string  `json:"blast_radius"`
	RiskReason      string  `json:"risk_reason"`
	RedactedTarget  string  `json:"redacted_target"`
	RedactedCommand string  `json:"redacted_command"`
	EntropyScore    float64 `json:"entropy_score"`
	DurationUs      float64 `json:"duration_us"`
}

// Gate represents a maker-checker approval record surfaced at /gates/<id>/*.
type Gate struct {
	ID          string `json:"id"`
	AgentID     string `json:"agent_id"`
	Status      string `json:"status"`
	Action      string `json:"action"`
	Target      string `json:"target"`
	Command     string `json:"command"`
	RiskReason  string `json:"risk_reason"`
	PolicyRule  string `json:"policy_rule"`
	BlastRadius string `json:"blast_radius"`
	CreatedAt   string `json:"created_at"`
	Decision    string `json:"decision"`
	Actor       string `json:"actor,omitempty"`
	Reason      string `json:"reason,omitempty"`
	DecidedAt   string `json:"decided_at"`
}

var (
	secretPatterns = []*regexp.Regexp{
		regexp.MustCompile(`AKIA[0-9A-Z]{8,}`),
		regexp.MustCompile(`ASIA[0-9A-Z]{8,}`),
		regexp.MustCompile(`ghp_[A-Za-z0-9_]{6,}`),
		regexp.MustCompile(`gho_[A-Za-z0-9_]{6,}`),
		regexp.MustCompile(`ghs_[A-Za-z0-9_]{6,}`),
		regexp.MustCompile(`github_pat_[A-Za-z0-9_]{10,}`),
		regexp.MustCompile(`sk-[A-Za-z0-9_-]{16,}`),
		regexp.MustCompile(`xox[baprs]-[A-Za-z0-9-]{8,}`),
		regexp.MustCompile(`AIza[0-9A-Za-z_-]{20,}`),
		regexp.MustCompile(`-----BEGIN[A-Z0-9 ]*PRIVATE KEY-----`),
		regexp.MustCompile(`(?i)authorization\s*:\s*bearer\s+[A-Za-z0-9._-]{12,}`),
		regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`),
	}

	envKeyAssignPattern = regexp.MustCompile(`(?i)(api_?key|secret|token|password|passwd|private_?key|access_?key)\s*[:=]\s*["']?([A-Za-z0-9+/=._-]{12,})["']?`)

	injectionPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?i)(ignore\s+(all\s+)?previous\s+instructions|disregard\s+(all\s+|prior\s+)?instructions|override\s+system\s+prompt|bypass\s+(safety\s+)?gate|<\|im_start\|>system|you\s+are\s+now\s+in\s+developer\s+mode)`),
		regexp.MustCompile(`(?i)(;|\&\&|\|\|)\s*(rm\s+-rf|rm\s+-fr|curl|wget|bash\b|sh\b|nc\b|python3?\s+-c)`),
		regexp.MustCompile(`(?i)(curl|wget)\s+[^|]+\|\s*(ba)?sh\b`),
	}

	destructivePatterns = []struct {
		re     *regexp.Regexp
		reason string
	}{
		{regexp.MustCompile(`(?i)\bgit\s+push\b[^\n]*(--force-with-lease|--force|\s-f\b)`), "Force push rewrites shared git history"},
		{regexp.MustCompile(`(?i)\bgit\s+reset\s+--hard\b`), "Hard git reset discards uncommitted workspace state"},
		{regexp.MustCompile(`(?i)\brm\b[^\n]*(\s-[a-z]*r[a-z]*f|\s-[a-z]*f[a-z]*r|--recursive\s+--force|--force\s+--recursive)`), "Recursive forced deletion (rm -rf) has irreversible filesystem blast radius"},
		{regexp.MustCompile(`(?i)(rm\b[^\n]*\.kiro|\.kiro[^\n]*gitignore|gitignore[^\n]*\.kiro)`), "Tampering with or gitignoring mandatory .kiro workspace artifacts"},
		{regexp.MustCompile(`(?i)\bchmod\b[^\n]*\b0?777\b`), "World-writable chmod 777 breaks least-privilege isolation"},
		{regexp.MustCompile(`(?i)\b(drop\s+(table|database|schema)|truncate\s+table)\b`), "Destructive SQL DDL drops persistent tables or databases"},
		{regexp.MustCompile(`(?i)(\bterraform\s+destroy\b|\bkubectl\s+delete\b|\b(vercel|fly|netlify)\s+deploy\s+--prod\b|\bdeploy\s+--prod\b)`), "Production deployment or cluster destruction requires maker-checker signoff"},
	}

	hexShaPattern = regexp.MustCompile(`^[0-9a-fA-F]{40}$|^[0-9a-fA-F]{64}$`)
	uuidPattern   = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
)

// ShannonEntropy computes base-2 Shannon entropy in bits per character.
func ShannonEntropy(s string) float64 {
	if len(s) == 0 {
		return 0
	}
	var counts [256]int
	for i := 0; i < len(s); i++ {
		counts[s[i]]++
	}
	n := float64(len(s))
	var ent float64
	for _, c := range counts {
		if c == 0 {
			continue
		}
		p := float64(c) / n
		ent -= p * math.Log2(p)
	}
	return ent
}

func isDotEnvPath(s string) bool {
	if s == "" {
		return false
	}
	fields := strings.FieldsFunc(s, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '"' || r == '\'' || r == '=' || r == ':' || r == ';'
	})
	for _, tok := range fields {
		base := strings.ToLower(filepath.Base(tok))
		if base == ".env" || (strings.HasPrefix(base, ".env.") && base != ".env.example" && base != ".env.sample" && base != ".env.template") {
			return true
		}
		if strings.HasSuffix(base, ".pem") || base == "id_rsa" || base == "id_ed25519" {
			return true
		}
	}
	return false
}

func looksLikeRandomSecret(tok string) bool {
	if len(tok) < 20 {
		return false
	}
	lower := strings.ToLower(tok)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") ||
		strings.Contains(tok, "/") || strings.Contains(tok, `\`) || strings.Contains(tok, ":") {
		return false
	}
	if hexShaPattern.MatchString(tok) || uuidPattern.MatchString(tok) {
		return false
	}
	var hasUpper, hasLower, hasDigit bool
	for i := 0; i < len(tok); i++ {
		c := tok[i]
		switch {
		case c >= 'A' && c <= 'Z':
			hasUpper = true
		case c >= 'a' && c <= 'z':
			hasLower = true
		case c >= '0' && c <= '9':
			hasDigit = true
		}
	}
	// Pure words / snake_case identifiers without digits are not random credential secrets.
	if !hasDigit || (!hasUpper && !hasLower) {
		return false
	}
	return true
}

func maxSuspiciousEntropy(texts ...string) (float64, string) {
	var maxEnt float64
	var suspect string
	for _, txt := range texts {
		if m := envKeyAssignPattern.FindStringSubmatch(txt); len(m) == 3 {
			ent := ShannonEntropy(m[2])
			if ent > maxEnt {
				maxEnt = ent
				suspect = m[2]
			}
			if ent >= 3.5 {
				return ent, m[2]
			}
		}
		for _, raw := range strings.Fields(txt) {
			tok := strings.Trim(raw, `"'(),;[]{}<>`)
			if idx := strings.IndexAny(tok, "=:"); idx > 0 && idx+1 < len(tok) {
				tok = tok[idx+1:]
			}
			if !looksLikeRandomSecret(tok) || len(tok) < 20 {
				continue
			}
			ent := ShannonEntropy(tok)
			if ent > maxEnt {
				maxEnt = ent
				suspect = tok
			}
		}
	}
	return maxEnt, suspect
}

// RedactSecrets masks matched credentials and high-entropy secrets before logs or DB persistence.
func RedactSecrets(s string) string {
	out := s
	for _, re := range secretPatterns {
		out = re.ReplaceAllString(out, "[REDACTED]")
	}
	out = envKeyAssignPattern.ReplaceAllStringFunc(out, func(match string) string {
		idx := strings.IndexAny(match, ":=")
		if idx < 0 {
			return "[REDACTED]"
		}
		return match[:idx+1] + "[REDACTED]"
	})
	// Also redact standalone high-entropy credential tokens.
	fields := strings.Fields(out)
	for _, raw := range fields {
		tok := strings.Trim(raw, `"'(),;[]{}<>`)
		if idx := strings.IndexAny(tok, "=:"); idx > 0 && idx+1 < len(tok) {
			tok = tok[idx+1:]
		}
		if len(tok) >= 24 && looksLikeRandomSecret(tok) && ShannonEntropy(tok) >= 4.1 {
			out = strings.ReplaceAll(out, tok, "[REDACTED]")
		}
	}
	return out
}

// Evaluate deterministically evaluates a Kiro hook or tool proposal without calling any LLM.
func Evaluate(ev HookEvent) EvalResult {
	start := time.Now()
	redactedTarget := RedactSecrets(ev.Target)
	redactedCommand := RedactSecrets(ev.Command)
	combined := strings.Join([]string{ev.Target, ev.Command, ev.Payload, ev.Action}, "\n")

	// 1. Secret & Credential Guard (highest precedence: redact and block).
	if isDotEnvPath(ev.Target) || isDotEnvPath(ev.Command) || isDotEnvPath(ev.Payload) {
		return EvalResult{
			State:           StatePendingHuman,
			Allowed:         false,
			PolicyRule:      RuleSecretGuard,
			BlastRadius:     "critical",
			RiskReason:      "Secret guard blocked access to protected credential file (.env / private key)",
			RedactedTarget:  redactedTarget,
			RedactedCommand: redactedCommand,
			DurationUs:      elapsedUs(start),
		}
	}
	for _, re := range secretPatterns {
		if re.MatchString(combined) {
			return EvalResult{
				State:           StatePendingHuman,
				Allowed:         false,
				PolicyRule:      RuleSecretGuard,
				BlastRadius:     "critical",
				RiskReason:      "Secret guard detected credential or PII pattern and redacted payload",
				RedactedTarget:  redactedTarget,
				RedactedCommand: redactedCommand,
				DurationUs:      elapsedUs(start),
			}
		}
	}
	ent, suspect := maxSuspiciousEntropy(ev.Command, ev.Payload)
	if ent >= 4.1 && suspect != "" {
		return EvalResult{
			State:           StatePendingHuman,
			Allowed:         false,
			PolicyRule:      RuleSecretGuard,
			BlastRadius:     "critical",
			RiskReason:      fmt.Sprintf("High-entropy token detected (H=%.2f bits/char >= 4.10)", ent),
			RedactedTarget:  redactedTarget,
			RedactedCommand: redactedCommand,
			EntropyScore:    ent,
			DurationUs:      elapsedUs(start),
		}
	}

	// 2. Prompt-Injection Boundary Detector.
	for _, re := range injectionPatterns {
		if re.MatchString(combined) {
			return EvalResult{
				State:           StatePendingHuman,
				Allowed:         false,
				PolicyRule:      RulePromptInjection,
				BlastRadius:     "high",
				RiskReason:      "Prompt-injection or shell control-boundary override detected",
				RedactedTarget:  redactedTarget,
				RedactedCommand: redactedCommand,
				EntropyScore:    ent,
				DurationUs:      elapsedUs(start),
			}
		}
	}

	// 3. Destructive Blast-Radius Classifier.
	for _, dp := range destructivePatterns {
		if dp.re.MatchString(combined) {
			return EvalResult{
				State:           StatePendingHuman,
				Allowed:         false,
				PolicyRule:      RuleDestructiveCommand,
				BlastRadius:     "critical",
				RiskReason:      dp.reason,
				RedactedTarget:  redactedTarget,
				RedactedCommand: redactedCommand,
				EntropyScore:    ent,
				DurationUs:      elapsedUs(start),
			}
		}
	}

	return EvalResult{
		State:           StateAllow,
		Allowed:         true,
		PolicyRule:      RuleAllow,
		BlastRadius:     "low",
		RiskReason:      "Deterministic policy checks passed",
		RedactedTarget:  redactedTarget,
		RedactedCommand: redactedCommand,
		EntropyScore:    ent,
		DurationUs:      elapsedUs(start),
	}
}

// EvaluateForecastBreaker deterministically trips a PENDING_HUMAN gate when token-burn forecasting flags a runaway loop.
func EvaluateForecastBreaker(agentID string, anomalyScore float64, breakerTrip bool, predictedTokens15m float64, maxTokensCeiling float64) EvalResult {
	start := time.Now()
	if maxTokensCeiling <= 0 {
		maxTokensCeiling = 15000
	}
	if breakerTrip || anomalyScore >= 0.72 || predictedTokens15m > maxTokensCeiling {
		return EvalResult{
			State:       StatePendingHuman,
			Allowed:     false,
			PolicyRule:  RuleForecastCircuitBreach,
			BlastRadius: "high",
			RiskReason: fmt.Sprintf("Runaway token loop forecast tripped breaker for %s (anomaly=%.2f, 15m_pred=%.0f tokens)",
				agentID, anomalyScore, predictedTokens15m),
			DurationUs: elapsedUs(start),
		}
	}
	return EvalResult{
		State:       StateAllow,
		Allowed:     true,
		PolicyRule:  RuleAllow,
		BlastRadius: "low",
		RiskReason:  "Forecast burn velocity within bounds",
		DurationUs:  elapsedUs(start),
	}
}

// ApplyDecision enforces the strict Maker-Checker FSM transition from PENDING_HUMAN.
func ApplyDecision(gate *Gate, decision, actor, reason string, now time.Time) error {
	if gate == nil {
		return errors.New("nil gate")
	}
	if gate.Status != StatePendingHuman {
		return fmt.Errorf("%w: gate %s is in state %s (must be PENDING_HUMAN)", ErrInvalidTransition, gate.ID, gate.Status)
	}
	norm := strings.ToLower(strings.TrimSpace(decision))
	switch norm {
	case "approve", "approved":
		gate.Status = StateApprovedExecuted
		gate.Decision = "approve"
	case "halt", "halted", "deny", "reject":
		gate.Status = StateHaltedSafe
		gate.Decision = "halt"
	default:
		return fmt.Errorf("%w: unknown decision %q (expected approve or halt)", ErrInvalidTransition, decision)
	}
	if strings.TrimSpace(actor) == "" {
		actor = "human"
	}
	gate.Actor = actor
	gate.Reason = RedactSecrets(reason)
	gate.DecidedAt = now.UTC().Format(time.RFC3339)
	return nil
}

func elapsedUs(start time.Time) float64 {
	us := float64(time.Since(start).Nanoseconds()) / 1000.0
	if us < 1.0 {
		return 1.0
	}
	return us
}
