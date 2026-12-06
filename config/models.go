package config

import "fmt"

// FindModelRule returns the first native rule matching (typ, name), or nil.
// Executor rules are skipped: to native model resolution they do not exist,
// so the cascade continues past them.
// Linear scan is intentional: the rule list is small and a single resolution
// does at most a few lookups, so an index would be premature.
func FindModelRule(rules []ModelRule, typ, name string) *ModelRule {
	for i := range rules {
		if rules[i].Type == typ && rules[i].Name == name && rules[i].Executor == "" {
			return &rules[i]
		}
	}
	return nil
}

// FindRoutingRule returns the first rule matching (typ, name), native or
// executor, or nil. Used where both kinds compete in one precedence order.
func FindRoutingRule(rules []ModelRule, typ, name string) *ModelRule {
	for i := range rules {
		if rules[i].Type == typ && rules[i].Name == name {
			return &rules[i]
		}
	}
	return nil
}

// UpsertModelRule overwrites the provider/model of an existing (typ, name) rule
// in place, or appends a new rule if none matches. Names are unique within a
// type, so there is at most one match.
func UpsertModelRule(rules []ModelRule, typ, name, provider, modelType string) []ModelRule {
	for i := range rules {
		if rules[i].Type == typ && rules[i].Name == name {
			rules[i].Provider = provider
			rules[i].ModelType = modelType
			rules[i].Executor = ""
			return rules
		}
	}
	return append(rules, ModelRule{Type: typ, Name: name, Provider: provider, ModelType: modelType})
}

// RemoveModelRule drops the rule matching (typ, name), returning the filtered
// slice. No-op if no rule matches.
func RemoveModelRule(rules []ModelRule, typ, name string) []ModelRule {
	out := rules[:0]
	for _, r := range rules {
		if r.Type == typ && r.Name == name {
			continue
		}
		out = append(out, r)
	}
	return out
}

// validateExecutorRules fails a config whose executor rules cannot route:
// wrong rule type, both provider and executor set, or an executor name that
// executors.executors does not define.
func (c *Config) validateExecutorRules() error {
	for _, r := range c.Thread.Models {
		if r.Executor == "" {
			continue
		}
		if r.Type != ModelRuleAgent && r.Type != ModelRuleSpecialty {
			return fmt.Errorf("thread.models: rule %s/%s: executor is allowed only on agent and specialty rules", r.Type, r.Name)
		}
		if r.Provider != "" {
			return fmt.Errorf("thread.models: rule %s/%s sets both provider and executor; pick one", r.Type, r.Name)
		}
		if r.Executor == ExecutorNative {
			return fmt.Errorf("thread.models: rule %s/%s: executor %q is implicit; set provider instead", r.Type, r.Name, ExecutorNative)
		}
		if _, ok := c.Executors.Spec(r.Executor); !ok {
			return fmt.Errorf("thread.models: rule %s/%s names executor %q, which executors.executors does not define", r.Type, r.Name, r.Executor)
		}
	}
	return nil
}
