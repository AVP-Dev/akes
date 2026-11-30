package decision

import "fmt"

type Profile struct {
	Name       string
	Version    int
	Operation  Operation
	Question   string
	Candidates []Candidate
	Threshold  float64
	Fallback   string
}

// Profiles are versioned decision contracts, not a workflow language. They are
// deliberately advisory; server-side policy and deterministic checks remain final.
var Profiles = map[string]Profile{
	"request_intent":            profile("request_intent", Classify, "What is the user's current intent?", .60, "treat as ordinary conversation", "discuss:Discuss a topic or ask a question", "plan:Develop or refine a plan", "implement:Make a requested change", "execute:Run an explicitly requested action"),
	"request_complexity":        profile("request_complexity", Choose, "How complex is the current request?", .65, "use normal conversation flow", "simple:One direct answer or deterministic operation", "moderate:Needs several reasoning steps or available read-only tools", "complex:Needs a multi-step plan, project work, or independent verification"),
	"context_relevance":         profile("context_relevance", Classify, "Does this prior context help answer the current request?", .70, "omit prior context", "relevant:Directly helps interpret the current request", "irrelevant:Does not help with the current request"),
	"memory_required":           profile("memory_required", Verify, "Is long-term memory needed to answer this request?", .75, "skip memory retrieval", "false:No, this can be answered without a stored user or project fact", "true:Yes, a stored user preference or project fact is needed"),
	"memory_candidate":          profile("memory_candidate", Verify, "Is this user-provided information a useful durable memory candidate?", .85, "do not create a memory candidate", "false:No, it is temporary, quoted, inferred, or low-value information", "true:Yes, it is an explicit or durable user/project fact"),
	"memory_type":               profile("memory_type", Classify, "What kind of durable memory is this?", .70, "leave uncategorized", "preference:User preference or working style", "project:Project fact or requirement", "decision:Architecture or product decision", "other:Other durable user-provided information"),
	"memory_durability":         profile("memory_durability", Choose, "How durable is this information?", .75, "do not persist automatically", "temporary:Short-lived or time-sensitive", "durable:Likely to remain useful in future conversations"),
	"memory_relation":           profile("memory_relation", Classify, "How does the new candidate relate to the existing memory?", .90, "leave memory unchanged", "new:New fact", "duplicate:Same fact already stored", "reinforcement:Independent confirmation of an existing fact", "update:Replaces or changes an existing fact", "contradiction:Conflicts with an existing fact", "unrelated:No meaningful relation"),
	"web_search_required":       profile("web_search_required", Verify, "Is current external information required to answer accurately?", .80, "answer without web and state limits if needed", "false:No, the request concerns stable knowledge or supplied context", "true:Yes, the request depends on current or externally verifiable facts"),
	"tool_required":             profile("tool_required", Verify, "Does this request need an AKES tool or external capability?", .75, "answer directly", "false:No tool is needed", "true:At least one tool or external capability is needed"),
	"tool_routing":              profile("tool_routing", Classify, "Which available capability best fits this request?", .70, "let the primary model choose tools", "web:Current web or external source lookup", "memory:Search stored user or project memory", "project:Read project files or status", "compute:Deterministic computation", "file:Extract or inspect an attachment", "none:No tool required"),
	"file_processing":           profile("file_processing", Classify, "What processing route best fits this extracted file content?", .70, "use existing generic text handling", "text:Use extracted text", "vision:Use an enabled vision capability", "ocr:Use OCR on extracted page images", "knowledge:Consider a project knowledge-base candidate", "review:Review the document against a request"),
	"model_routing":             profile("model_routing", Classify, "What model capability best fits this request?", .70, "use the explicitly selected model", "chat:Ordinary dialogue", "analysis:Complex analysis", "code:Programming task", "vision:Image or visual evidence", "long_context:Needs longer context", "verification:Independent result checking", "local_only:Must stay local"),
	"task_complexity":           profile("task_complexity", Choose, "How much coordination does this task need?", .70, "use ordinary task handling", "small:One bounded change", "medium:Several related changes or checks", "large:Multiple phases or dependencies"),
	"execution_strategy":        profile("execution_strategy", Classify, "Which high-level strategy should be considered?", .70, "answer directly", "answer_directly:Provide an answer without a tool", "use_tool:Use an existing allowed tool", "execute_code:Consider code execution only where already supported and approved", "delegate_agent:Use an existing authorized read-only or task agent", "research:Gather external evidence", "verify_result:Check existing result evidence", "request_approval:Ask for explicit approval"),
	"action_risk":               profile("action_risk", Classify, "What is the apparent risk class of this proposed action?", .95, "require existing policy evaluation", "allow:Low apparent risk", "require_approval:Potential side effects or uncertain scope", "deny:Apparently prohibited or harmful", "uncertain:Insufficient information"),
	"approval_recommendation":   profile("approval_recommendation", Classify, "What approval handling is recommended for this action?", .95, "follow the existing approval policy", "allow:No additional approval appears necessary under current policy", "require_approval:Explicit user approval should be requested", "deny:Action appears disallowed", "uncertain:Cannot assess safely"),
	"plan_completeness":         profile("plan_completeness", Classify, "Does the plan cover the material requirements and acceptance criteria?", .90, "needs human or critic review", "ready:All material requirements are represented", "incomplete:A material requirement is missing", "needs_review:Cannot determine from the supplied plan"),
	"step_completeness":         profile("step_completeness", Classify, "Is there evidence that this required step is complete?", .90, "keep the step open", "complete:Relevant evidence supports completion", "incomplete:Required work remains", "needs_review:Evidence is ambiguous"),
	"evidence_relevance":        profile("evidence_relevance", Evaluate, "How strongly does this evidence support the stated criterion?", .90, "do not count as proof", "none:Does not support the criterion", "weak:Indirect or incomplete support", "strong:Directly supports the criterion"),
	"verification_completeness": profile("verification_completeness", Classify, "Are all required verification checks represented by real results?", .90, "verification remains incomplete", "verified:Required checks have successful evidence", "insufficient_evidence:Some required evidence is absent", "failed:A required check failed", "needs_review:Evidence cannot be interpreted"),
	"acceptance_readiness":      profile("acceptance_readiness", Classify, "Is the result ready for acceptance based on the supplied evidence?", .95, "keep acceptance pending", "accepted:Every mandatory criterion has evidence and passed", "rejected:A mandatory criterion failed", "incomplete:A mandatory criterion remains open", "needs_review:Evidence is insufficient or ambiguous"),
	"response_verification":     profile("response_verification", Classify, "Does this response address the user's request with sufficient support?", .85, "deliver with a clear uncertainty statement", "adequate:Addresses the request and material constraints", "missing_requirement:Ignores a material requirement", "needs_evidence:Important claims need evidence", "needs_tool:An available tool should be used first", "needs_revision:Response needs correction"),
}

func profile(name string, operation Operation, question string, threshold float64, fallback string, options ...string) Profile {
	p := Profile{Name: name, Version: 1, Operation: operation, Question: question, Threshold: threshold, Fallback: fallback}
	for _, option := range options {
		for i := 0; i < len(option); i++ {
			if option[i] == ':' {
				p.Candidates = append(p.Candidates, Candidate{ID: option[:i], Description: option[i+1:]})
				break
			}
		}
	}
	return p
}

func RequestForProfile(name, state, caller string) (Request, error) {
	p, ok := Profiles[name]
	if !ok {
		return Request{}, fmt.Errorf("unknown decision profile %q", name)
	}
	return Request{
		Profile: p.Name, ProfileVersion: p.Version, Operation: p.Operation,
		Question: p.Question, State: state, Candidates: append([]Candidate(nil), p.Candidates...),
		Threshold: p.Threshold, Caller: caller,
	}, nil
}
