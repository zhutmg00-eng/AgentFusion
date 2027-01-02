package orchestration

// SwarmPlan is deliberately side-effect free. The board snapshot and sender come
// from the host (not model arguments). The Go session host (sessionflow) is the
// one board writer; file isolation and integration live in kernel/swarmfs.
import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

type swarmActor struct {
	Name   string `json:"name"`
	Role   string `json:"role"`
	Killed bool   `json:"killed"`
}
type swarmEvent struct {
	Seq                 int `json:"seq"`
	From, Kind, Verdict string
	Mentions            []string
}
type swarmInput struct {
	Op, From, Name, Role, Kind, Verdict, Body                             string
	To                                                                    []string
	Members                                                               []swarmActor
	Posts                                                                 []swarmEvent
	PostCount, MaxWorkers, MaxPosts, BodyMax, BriefMax, Window, BounceMax int
}
type swarmPlan struct {
	OK       bool     `json:"ok"`
	Reason   string   `json:"reason,omitempty"`
	Mentions []string `json:"mentions"`
	Wake     []string `json:"wake"`
	HeldWake []string `json:"heldWake"`
	Breaker  []string `json:"breaker"`
}

var swarmName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,23}$`)
var numbered = regexp.MustCompile(`^[0-9]+$`)

func asciiWord(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_'
}
func letter(b byte) bool { return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' }

// Match the legacy ASCII mention boundary (not a Unicode word-boundary regex).
func swarmMentions(body string) []string {
	var out []string
	for i := 0; i < len(body); i++ {
		if body[i] != '@' || i+1 >= len(body) || !letter(body[i+1]) {
			continue
		}
		if i > 0 && (asciiWord(body[i-1]) || body[i-1] == '@' || body[i-1] == '.' || body[i-1] == '-') {
			continue
		}
		j := i + 2
		for j < len(body) && (letter(body[j]) || body[j] >= '0' && body[j] <= '9' || body[j] == '-') {
			j++
		}
		if j-i-1 <= 24 && (j == len(body) || !asciiWord(body[j])) {
			out = appendUnique(out, strings.ToLower(body[i+1:j]))
		}
		i = j - 1
	}
	return out
}
func appendUnique(a []string, s string) []string {
	for _, v := range a {
		if v == s {
			return a
		}
	}
	return append(a, s)
}
func containsName(a []string, s string) bool {
	for _, v := range a {
		if v == s {
			return true
		}
	}
	return false
}
func PlanSwarm(raw json.RawMessage) (any, error) {
	var in swarmInput
	if len(raw) > 4<<20 || json.Unmarshal(raw, &in) != nil || len(in.Members) > 1024 || len(in.Posts) > 5000 || in.PostCount < 0 || in.Window < 1 || in.BounceMax < 1 || in.MaxWorkers < 1 || in.BodyMax < 1 || in.BriefMax < 1 || in.MaxPosts < 1 {
		return nil, errors.New("invalid swarm decision snapshot")
	}
	deny := func(s string) (any, error) { return swarmPlan{Reason: s}, nil }
	members := map[string]swarmActor{}
	live := 0
	verifiers := []string{}
	for _, m := range in.Members {
		if !swarmName.MatchString(m.Name) {
			return nil, errors.New("invalid member")
		}
		if _, ok := members[m.Name]; ok {
			return nil, errors.New("duplicate member")
		}
		members[m.Name] = m
		if m.Name != "coordinator" && !m.Killed {
			live++
			if m.Role == "verifier" {
				verifiers = append(verifiers, m.Name)
			}
		}
	}
	sender, ok := members[in.From]
	if !ok {
		return deny("只有 swarm 成员可以发帖。")
	}
	if sender.Killed {
		return deny("你已被移出 swarm，不能再发帖。")
	}
	plan := swarmPlan{OK: true, Mentions: []string{}, Wake: []string{}, HeldWake: []string{}, Breaker: []string{}}
	switch in.Op {
	case "add":
		if sender.Name != "coordinator" {
			return deny("这个工具只有协调者能用。")
		}
		if !swarmName.MatchString(in.Name) {
			return deny("成员名需为 1-24 位小写字母、数字或连字符，并以字母开头，例如 parser、api-tests、fix-1。")
		}
		if containsName([]string{"coordinator", "all", "user", "system", "monitor", "everyone", "here"}, in.Name) {
			return deny("「" + in.Name + "」是保留名，请换一个。")
		}
		if _, ok := members[in.Name]; ok {
			return deny("已经有名为 @" + in.Name + " 的成员。")
		}
		if !containsName([]string{"worker", "verifier", "scout"}, in.Role) {
			return deny("role 只能是 worker、verifier 或 scout。")
		}
		if live >= in.MaxWorkers {
			return deny(fmt.Sprintf("成员已达上限（%d 个），先移除已完成的成员或合并任务。", in.MaxWorkers))
		}
		if in.Body == "" {
			return deny("swarm_add_worker 需要 brief：写清负责什么、不碰什么、怎样算完成。")
		}
		if length(in.Body) > in.BriefMax {
			return deny(fmt.Sprintf("brief 过长（%d > %d 字符），请精简。", length(in.Body), in.BriefMax))
		}
	case "post":
		k, b := in.Kind, in.Body
		if !containsName([]string{"task", "update", "question", "answer", "result", "review", "verdict", "done"}, k) || k == "done" && in.From != "coordinator" {
			return deny("kind 只能是 task、update、question、answer、result、review、verdict。")
		}
		if k == "task" && in.From != "coordinator" {
			return deny("只有协调者能发布 task。")
		}
		if b == "" {
			return deny("board_post 的 body 不能为空。")
		}
		if length(b) > in.BodyMax {
			return deny(fmt.Sprintf("内容过长（%d > %d 字符）：只贴结论、关键片段和文件路径，细节留在文件里。", length(b), in.BodyMax))
		}
		if k == "verdict" {
			if in.Verdict != "pass" && in.Verdict != "fail" {
				return deny("kind=verdict 时 verdict 必须是 pass 或 fail。")
			}
			if sender.Role != "verifier" {
				return deny("只有验证者可以发布 verdict。")
			}
		}
		if in.PostCount >= in.MaxPosts && in.From != "coordinator" {
			return deny("看板消息已达上限，请把最终结果 @coordinator 后结束本轮。")
		}
		unknown := []string{}
		add := func(n string) {
			if n != in.From {
				plan.Mentions = appendUnique(plan.Mentions, n)
			}
		}
		all := append(append([]string{}, in.To...), swarmMentions(b)...)
		for _, name := range all {
			if name == "all" || name == "everyone" {
				for _, m := range in.Members {
					if m.Name != "coordinator" && !m.Killed {
						add(m.Name)
					}
				}
				continue
			}
			if _, ok := members[name]; ok {
				add(name)
				continue
			}
			found := false
			for _, m := range in.Members {
				if m.Name != "coordinator" && !m.Killed && strings.HasPrefix(m.Name, name+"-") && numbered.MatchString(m.Name[len(name)+1:]) {
					found = true
					add(m.Name)
				}
			}
			if !found && containsName(in.To, name) {
				unknown = append(unknown, "@"+name)
			}
		}
		if len(unknown) > 0 {
			names := []string{}
			for _, m := range in.Members {
				names = append(names, "@"+m.Name)
			}
			return deny("没有这些成员：" + strings.Join(unknown, " ") + "。当前成员：" + strings.Join(names, " ") + "。")
		}
		base := append([]string{}, plan.Mentions...)
		normal := append([]string{}, base...)
		if k == "result" && in.From != "coordinator" {
			if len(verifiers) > 0 {
				for _, n := range verifiers {
					if n != in.From {
						normal = appendUnique(normal, n)
					}
				}
			} else {
				normal = appendUnique(normal, "coordinator")
			}
		}
		if k == "verdict" || k == "question" && len(base) == 0 {
			base = appendUnique(base, "coordinator")
			normal = appendUnique(normal, "coordinator")
		}
		if in.From != "coordinator" && len(plan.Mentions) == 1 && plan.Mentions[0] != "coordinator" && k != "result" && k != "verdict" {
			a, b := in.From, plan.Mentions[0]
			n := 1
			for _, p := range in.Posts {
				if p.Seq <= in.PostCount+1-in.Window {
					continue
				}
				if p.Kind == "result" || p.Kind == "verdict" {
					n = -1
					break
				}
				if p.From == a && containsName(p.Mentions, b) || p.From == b && containsName(p.Mentions, a) {
					n++
				}
			}
			if n >= in.BounceMax {
				plan.Breaker = []string{a, b}
			}
		}
		for _, n := range normal {
			if n != in.From && !containsName(plan.Breaker, n) {
				plan.Wake = appendUnique(plan.Wake, n)
			}
		}
		for _, n := range base {
			if n != in.From && !containsName(plan.Breaker, n) && !(k == "result" && containsName(verifiers, n)) {
				plan.HeldWake = appendUnique(plan.HeldWake, n)
			}
		}
	case "finish":
		if sender.Name != "coordinator" {
			return deny("这个工具只有协调者能用。")
		}
		if in.Body == "" {
			return deny("swarm_finish 需要 summary：给用户的结论。")
		}
		if len(verifiers) > 0 {
			result, pass, fail := 0, 0, 0
			for _, p := range in.Posts {
				if p.Kind == "result" && p.From != "coordinator" && !containsName(verifiers, p.From) {
					result = p.Seq
				}
				if p.Kind == "verdict" && p.Verdict == "pass" && containsName(verifiers, p.From) {
					pass = p.Seq
				}
				if p.Kind == "verdict" && p.Verdict == "fail" {
					fail = p.Seq
				}
			}
			if pass == 0 || pass <= result || pass <= fail {
				names := "@" + strings.Join(verifiers, " @")
				if fail > pass {
					return deny(fmt.Sprintf("验证未通过（#%d verdict=fail）。先让对应成员修复，再请 %s 复核通过后收尾。", fail, names))
				}
				return deny("收尾前需要 " + names + " 对最新结果给出 verdict=pass（board_post kind=verdict）。")
			}
		}
	default:
		return nil, errors.New("unknown swarm decision")
	}
	return plan, nil
}
