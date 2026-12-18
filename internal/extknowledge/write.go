package extknowledge

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/l4ci/rota/internal/bulletedit"
	"github.com/l4ci/rota/internal/bulletfmt"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/stamp"
	"github.com/l4ci/rota/internal/topicmatch"
)

// exact finds the index entry a write targets; the rule is
// topicmatch.WriteIndex (never a partial match).
func exact(want string, topics []Topic) (Topic, bool) {
	i, ok := topicmatch.WriteIndex(want, entries(topics))
	if !ok {
		return Topic{}, false
	}
	return topics[i], true
}

// plan is the files a write changes, by repo-relative path.
type plan struct {
	files   map[string]string
	order   []string
	deletes []string // tracked files the commit removes (git rm)
	message string
	slug    string
}

func (p *plan) set(rel, content string) {
	if p.files == nil {
		p.files = map[string]string{}
	}
	if _, ok := p.files[rel]; !ok {
		p.order = append(p.order, rel)
	}
	p.files[rel] = content
}

// topicFile resolves a topic name to its index entry and the topic file's
// content, the one path every write that touches an existing bullet goes
// through. An unknown topic (or a base without an index) is ErrNotFound; an
// indexed topic whose file is not written yet returns nil content.
func (c Clone) topicFile(name string) (Topic, []byte, error) {
	topics, err := c.Topics()
	if err != nil {
		return Topic{}, nil, err
	}
	t, ok := exact(name, topics)
	if !ok {
		return Topic{}, nil, fmt.Errorf("%w: topic %q is not in %s", ErrNotFound, name, c.indexName())
	}
	raw, err := c.readRegular(filepath.Join(c.Dir, filepath.FromSlash(t.File)))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return t, nil, nil
		}
		return Topic{}, nil, err
	}
	return t, raw, nil
}

// Add writes one bullet under the topic, creating the topic file and its
// index line when the topic is new, then lands it by the repo's policy. A
// bullet whose title already exists (case-insensitive) in the topic file, or in
// any file of a split topic's family, is a no-op.
func (c Clone) Add(ctx context.Context, in AddIn) (res WriteResult, err error) {
	for _, f := range []struct{ what, s string }{{"title", in.Title}, {"body", strings.TrimRight(in.Body, "\r\n")}, {"topic", in.Topic}, {"hook", in.Hook}, {"source", in.Source}} {
		if err := bulletfmt.CheckLine(f.what, f.s); err != nil {
			return WriteResult{}, err
		}
	}
	if err := bulletfmt.CheckTitle(in.Title); err != nil {
		return WriteResult{}, err
	}
	in.Title = strings.TrimSpace(in.Title)
	if err := bulletfmt.CheckDate(in.Date); err != nil {
		return WriteResult{}, err
	}
	err = c.mutate(ctx, func() error {
		res, err = c.add(ctx, in)
		return err
	})
	return res, err
}

// add plans and lands an addition while mutate owns the checkout.
func (c Clone) add(ctx context.Context, in AddIn) (WriteResult, error) {
	pol, err := c.Policy()
	if err != nil {
		return WriteResult{}, err
	}
	t, raw, err := c.topicFile(in.Topic)
	known := err == nil
	if err != nil && !errors.Is(err, ErrNotFound) {
		return WriteResult{}, err
	}
	date := in.Date
	if date == "" {
		date = stamp.Date(c.now())
	}
	st := date
	if in.Source != "" {
		st += " source:" + in.Source
	}
	if len(in.Seen) > 0 {
		st += " seen:" + in.Seen.String()
	}
	bullet := bulletfmt.Render(in.Title, strings.TrimRight(in.Body, "\n"), st)

	a := &addTarget{c: c, ctx: ctx, in: in, pol: pol, t: t, raw: raw, known: known}
	if known {
		if t.Split || t.Parent != "" {
			a.fam = family(t)
		}
	} else if a.parent, a.sub, a.isSub, err = c.newSubtopic(in.Topic); err != nil {
		return WriteResult{}, err
	}
	res, err := bulletedit.Add(a, in.Title, bullet, fmt.Sprintf("knowledge: add %q to %s", in.Title, in.Topic))
	if err != nil {
		return a.res, err
	}
	if !res.Changed {
		return WriteResult{Policy: pol}, nil
	}
	return a.res, nil
}

// addTarget is the topic an add writes into: an existing file, a new subtopic
// of a split topic, or a new topic. It is a bulletedit.Target whose Commit
// plans the files and lands them.
type addTarget struct {
	c     Clone
	ctx   context.Context
	in    AddIn
	pol   Policy
	t     Topic
	raw   []byte
	known bool
	fam   string // the split topic whose files share one title rule
	// parent, sub and isSub describe a new subtopic of a split topic.
	parent Topic
	sub    string
	isSub  bool
	res    WriteResult
}

func (a *addTarget) Lines() []string                         { return strings.Split(string(a.raw), "\n") }
func (a *addTarget) Skip(int) bool                           { return false }
func (a *addTarget) Where() string                           { return fmt.Sprintf("in %q", a.in.Topic) }
func (a *addTarget) Refuse(bulletedit.Refusal, string) error { return nil }
func (a *addTarget) CheckFree(string, int) error             { return nil }

// Find is the title namespace an add checks, answering the stored title: the split family, the one file of
// a flat topic, and nothing for a new topic.
func (a *addTarget) Find(title string) (string, bool, error) {
	switch {
	case a.known && a.fam != "":
		return a.c.familyFindTitle(a.fam, title)
	case a.known:
		stored, ok := findTitle(string(a.raw), title)
		return stored, ok, nil
	case a.isSub:
		return a.c.familyFindTitle(a.parent.Name, title)
	}
	return "", false, nil
}

func (a *addTarget) Commit(ch bulletedit.Change) (err error) {
	p := &plan{}
	bullet := ch.Bullet
	c, in, t := a.c, a.in, a.t
	switch {
	case a.known:
		body := string(a.raw)
		if body == "" {
			body = "# " + t.Name + "\n\n"
		}
		if t.Split {
			p.set(t.File, insertBulletBelowSubIndex(body, bullet))
		} else {
			p.set(t.File, insertBullet(body, bullet))
		}
		p.slug = t.Slug
	case a.isSub:
		parent, sub := a.parent, a.sub
		hook := in.Hook
		if hook == "" {
			hook = in.Title
		}
		ns, err := c.createSubtopic(strings.TrimSuffix(parent.File, "/README.md"), parent, sub, hook)
		if err != nil {
			return err
		}
		readme, err := c.readRegular(filepath.Join(c.Dir, filepath.FromSlash(parent.File)))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		body := string(readme)
		if body == "" {
			body = "# " + parent.Name + "\n\n"
		}
		p.set(parent.File, insertSubIndex(body, ns.indexLine))
		p.set(ns.file, ns.heading+"\n\n"+bullet+"\n")
		p.slug = topicmatch.Slugify(parent.Name + " " + sub)
	default:
		slug := topicmatch.Slugify(in.Topic)
		if slug == "" {
			return fmt.Errorf("%w: topic %q has no usable file name", ErrNotFound, in.Topic)
		}
		if !validIndexName(in.Topic) {
			return fmt.Errorf("%w: topic name %q must be one line without ]", ErrContent, in.Topic)
		}
		hook := in.Hook
		if hook == "" {
			hook = in.Title
		}
		idx, err := c.readRegular(filepath.Join(c.Dir, c.indexName()))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		text := string(idx)
		if text == "" {
			text = "# Knowledge index\n\n"
		} else if !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		text += fmt.Sprintf("- [%s](%s/%s.md) — %s\n", in.Topic, TopicsDir, slug, hook)
		p.set(c.indexName(), text)
		p.set(filepath.ToSlash(filepath.Join(TopicsDir, slug+".md")), "# "+in.Topic+"\n\n"+bullet+"\n")
		p.slug = slug
	}
	p.message = ch.Message
	a.res, err = c.land(a.ctx, a.pol, p)
	return err
}

// findTitle returns the stored title of the bullet of a topic file's content
// titled title, ignoring case; an exact match wins over a case variant.
func findTitle(body, title string) (stored string, ok bool) {
	for _, sp := range bulletfmt.Spans(strings.Split(body, "\n")) {
		if sp.Title == "" {
			continue
		}
		if sp.Title == title {
			return sp.Title, true
		}
		if !ok && strings.EqualFold(sp.Title, title) {
			stored, ok = sp.Title, true
		}
	}
	return stored, ok
}

// familyFindTitle returns the stored title of the bullet titled title in any
// file of the split topic fam (README, subtopics, stray flat file): split
// treats them as one namespace, so add does too.
func (c Clone) familyFindTitle(fam, title string) (stored string, ok bool, err error) {
	w, err := c.walk([]string{fam}, true)
	if err != nil {
		return "", false, err
	}
	for _, f := range w.Files {
		s, found := findTitle(f.Content, title)
		if found && (!ok || s == title) {
			stored, ok = s, true
		}
	}
	return stored, ok, nil
}

// newSubtopic reads a topic name of the form "Topic: Subtopic" that names no
// existing topic. ok is true when Topic is a split topic, so the subtopic can
// be created under it. A name with a second ": " level, or a subtopic under a
// flat topic, or under no topic at all, is refused (exit 3) with the way out:
// add the topic first, then split it.
func (c Clone) newSubtopic(name string) (parent Topic, sub string, ok bool, err error) {
	parts := strings.Split(name, ": ")
	if len(parts) < 2 {
		return Topic{}, "", false, nil
	}
	topics, err := c.Topics()
	if errors.Is(err, ErrNotFound) {
		return Topic{}, "", false, nil // no index yet: the first topic creates it
	}
	if err != nil {
		return Topic{}, "", false, err
	}
	head := strings.TrimSpace(parts[0])
	var roots []Topic
	for _, t := range topics {
		if t.Parent == "" {
			roots = append(roots, t)
		}
	}
	if t, ok := exact(head, roots); ok {
		switch {
		case len(parts) > 2:
			return Topic{}, "", false, fmt.Errorf("%w: %q is two levels deep; subtopics nest one level (%s: <Subtopic>)", ErrNotFound, name, t.Name)
		case !t.Split:
			return Topic{}, "", false, fmt.Errorf("%w: %q is a flat topic, so it has no subtopics; split it first: rota knowledge split --external --topic %q", ErrNotFound, t.Name, t.Name)
		}
		sub = strings.TrimSpace(strings.Join(parts[1:], ": "))
		if sub == "" {
			return Topic{}, "", false, fmt.Errorf("%w: %q has an empty subtopic name", ErrNotFound, name)
		}
		return t, sub, true, nil
	}
	return Topic{}, "", false, fmt.Errorf("%w: %q has no topic %q to hold a subtopic; add to %q first, then split it: rota knowledge split --external --topic %q", ErrNotFound, name, head, head, head)
}

// newSub is a subtopic file about to be created: where it goes and the two
// lines every creation writes (the parent's sub-index entry and its heading).
type newSub struct {
	file, indexLine, heading string
}

// checkSubName is the one rule for a subtopic name, shared by add and split:
// one line, no [, ] or ": ", and a usable file name. It returns the slug.
func checkSubName(name string) (string, error) {
	if !validIndexName(name) || strings.Contains(name, "[") || strings.Contains(name, ": ") {
		return "", fmt.Errorf("%w: subtopic name %q must be one line without [, ] or %q", ErrUsage, name, ": ")
	}
	slug := topicmatch.Slugify(name)
	if slug == "" || slug == "readme" {
		return "", fmt.Errorf("%w: subtopic %q has no usable file name", ErrUsage, name)
	}
	return slug, nil
}

// createSubtopic checks sub's name and that its file in dir (the parent's
// directory) is free, and renders the sub-index line and heading for it under
// parent. Add and split both call it; each writes the results into its own plan.
func (c Clone) createSubtopic(dir string, parent Topic, sub, hook string) (newSub, error) {
	slug, err := checkSubName(sub)
	if err != nil {
		return newSub{}, err
	}
	rel := dir + "/" + slug + ".md"
	if _, err := os.Lstat(filepath.Join(c.Dir, filepath.FromSlash(rel))); err == nil {
		return newSub{}, fmt.Errorf("%w: %s exists but %s does not list it", ErrContent, rel, parent.File)
	}
	return newSub{
		file:      rel,
		indexLine: fmt.Sprintf("- [%s](%s.md) — %s", sub, slug, hook),
		heading:   "# " + parent.Name + ": " + sub,
	}, nil
}

// insertBulletBelowSubIndex puts bullet above the first bullet of a split
// topic's README that is not a sub-index line, or at its end.
func insertBulletBelowSubIndex(body, bullet string) string {
	return insertBulletAt(body, bullet, func(line string) bool { return !isSubIndexLine(line) })
}

// insertSubIndex adds a sub-index line after the last one of a split topic's
// README, or below its title when it has none.
func insertSubIndex(body, line string) string {
	lines := strings.Split(body, "\n")
	last := -1
	for i, l := range lines {
		if isSubIndexLine(l) {
			last = i
		}
	}
	if last >= 0 {
		return strings.Join(append(lines[:last+1:last+1], append([]string{line}, lines[last+1:]...)...), "\n")
	}
	if spans := bulletfmt.Spans(lines); len(spans) > 0 {
		i := spans[0].Start
		return strings.Join(append(lines[:i:i], append([]string{line, ""}, lines[i:]...)...), "\n")
	}
	return strings.TrimRight(body, "\n") + "\n\n" + line + "\n"
}

// insertBullet puts bullet above the first bullet of body, or at its end.
func insertBullet(body, bullet string) string {
	return insertBulletAt(body, bullet, func(string) bool { return true })
}

// insertBulletAt puts bullet above the first bullet of body that take accepts,
// or at its end.
func insertBulletAt(body, bullet string, take func(line string) bool) string {
	lines := strings.Split(body, "\n")
	for _, sp := range bulletfmt.Spans(lines) {
		if take(lines[sp.Start]) {
			return strings.Join(append(lines[:sp.Start:sp.Start], append([]string{bullet}, lines[sp.Start:]...)...), "\n")
		}
	}
	return strings.TrimRight(body, "\n") + "\n\n" + bullet + "\n"
}

// Amend edits the one bullet under the topic that contains the fragment
// (case-sensitive): it appends text before the date stamp and rewrites the
// stamp's date and seen: list, then lands it by policy.
func (c Clone) Amend(ctx context.Context, in AmendIn) (res WriteResult, err error) {
	if err := bulletfmt.CheckLine("text", strings.TrimRight(in.Text, "\r\n")); err != nil {
		return WriteResult{}, err
	}
	if in.Text == "" && in.Date == "" && in.Seen == nil {
		return WriteResult{}, fmt.Errorf("%w: amend needs text, a date or a seen list", ErrUsage)
	}
	if err := bulletfmt.CheckDate(in.Date); err != nil {
		return WriteResult{}, err
	}
	err = c.mutate(ctx, func() error {
		res, err = c.amend(ctx, in)
		return err
	})
	return res, err
}

func (c Clone) amend(ctx context.Context, in AmendIn) (WriteResult, error) {
	e, err := c.beginEdit(in.Topic)
	if err != nil {
		return WriteResult{}, err
	}
	hit, err := bulletedit.SelectFragment(amendTarget{editTarget{e, ctx}}, in.Fragment)
	if err != nil {
		return WriteResult{}, err
	}
	hit += stampLine(e.lines[hit:bulletfmt.End(e.lines, hit)])
	l := e.lines[hit]
	body, tail := bulletfmt.SplitStamp(l)
	text := strings.TrimRight(body, " ")
	if in.Text != "" {
		text += " " + in.Text
	}
	st := strings.TrimSpace(tail)
	if in.Date != "" || in.Seen != nil {
		if st == "" && in.Date == "" {
			return WriteResult{}, fmt.Errorf("%w: the bullet has no stamp; give --date too so it gets one", ErrUsage)
		}
		st = editStamp(st, in.Date, in.Seen)
	}
	if st != "" {
		text += " " + st
	}
	if tail != "" && strings.TrimSpace(body) == "" {
		// SplitStamp includes the indentation when the stamp stands alone.
		text = l[:strings.Index(l, "<!--")] + strings.TrimLeft(text, " ")
	}
	e.lines[hit] = text
	return e.land(ctx, fmt.Sprintf("knowledge: amend %q in %s", strings.TrimSpace(in.Fragment), in.Topic))
}

// startBranch is the branch a write lands on when the policy names none: the
// upstream's branch name, else the current branch.
func (c Clone) startBranch(ctx context.Context, cur string) string {
	if up, err := c.out(ctx, "rev-parse", "--abbrev-ref", "@{u}"); err == nil {
		if _, name, ok := strings.Cut(up, "/"); ok && name != "" {
			return name
		}
	}
	return cur
}

// writable refuses to clobber anything that exists and is not a regular file,
// or a regular file git does not track.
func (c Clone) writable(ctx context.Context, rel, dst string) error {
	fi, err := os.Lstat(dst)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%w: %s is not a regular file; refusing to write through it", ErrDirty, rel)
	}
	if _, err := c.out(ctx, "ls-files", "--error-unmatch", "--", lit(rel)); err != nil {
		return fmt.Errorf("%w: untracked %s would be overwritten", ErrDirty, rel)
	}
	return nil
}

// land writes the plan, commits it and follows the policy: push to the policy
// branch (one pull --rebase and retry when rejected), or push a branch and
// open a PR. The commit message carries no trailer.
func (c Clone) land(ctx context.Context, pol Policy, p *plan) (res WriteResult, err error) {
	res = WriteResult{Changed: true}
	res.File = p.order[len(p.order)-1]
	remote := c.hasRemote(ctx)
	cur, err := c.out(ctx, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return res, err
	}
	if pol.Branch == "" {
		if cur == "HEAD" {
			return res, fmt.Errorf("%w: %s is on a detached HEAD and the policy names no branch", ErrPolicy, c.Dir)
		}
		pol.Branch = c.startBranch(ctx, cur)
		if !branchRe.MatchString(pol.Branch) || strings.Contains(pol.Branch, "..") {
			return res, fmt.Errorf("%w: branch %q is not a plain branch name", ErrPolicy, pol.Branch)
		}
	} else if pol.Write == "push" && cur != pol.Branch {
		return res, fmt.Errorf("%w: %s is on %q but the policy branch is %q; switch it first", ErrPolicy, c.Dir, cur, pol.Branch)
	}
	res.Policy = pol
	for _, rel := range p.order {
		dst := filepath.Join(c.Dir, filepath.FromSlash(rel))
		if err := c.writable(ctx, rel, dst); err != nil {
			return res, err
		}
		if _, err := fsio.CheckProjectFile(c.Dir, dst); err != nil {
			return res, err
		}
	}
	for _, rel := range p.deletes {
		dst := filepath.Join(c.Dir, filepath.FromSlash(rel))
		if fi, err := os.Lstat(dst); err == nil && !fi.Mode().IsRegular() {
			return res, fmt.Errorf("%w: %s is not a regular file; refusing to delete it", ErrDirty, rel)
		}
		if _, err := fsio.CheckProjectFile(c.Dir, dst); err != nil {
			return res, err
		}
	}
	if pol.Write == "pr" {
		res.Branch = fmt.Sprintf("rota-knowledge/%s-%s", p.slug, c.now().UTC().Format("20060102T150405"))
		if _, err := c.out(ctx, "switch", "-q", "-c", res.Branch); err != nil {
			return res, err
		}
		committed := false
		defer func() {
			if !committed {
				// Drop the half-written plan and the branch it started.
				c.rollback(ctx, p)
			}
			_, _ = c.out(ctx, "switch", "-q", cur)
			if !committed {
				_, _ = c.out(ctx, "branch", "-D", res.Branch)
			}
		}()
		if err := c.writeAndCommit(ctx, p); err != nil {
			return res, err
		}
		committed = true
		if !remote {
			return res, fmt.Errorf("%w: pr mode needs a remote on %s", ErrPush, c.Dir)
		}
		if _, err := c.out(ctx, "push", "-q", "-u", "origin", res.Branch); err != nil {
			return res, fmt.Errorf("%w: %v", ErrPush, err)
		}
		url, err := c.openPR(ctx, pol, res.Branch, p.message)
		if err != nil {
			return res, err
		}
		res.PR = url
		return res, nil
	}
	if err := c.writeAndCommit(ctx, p); err != nil {
		// The clone was clean before this write: drop what it half-did, so the
		// next write is not refused as dirty.
		c.rollback(ctx, p)
		return res, err
	}
	if !remote {
		return res, nil
	}
	refspec := "HEAD:" + pol.Branch
	if _, err := c.out(ctx, "push", "-q", "origin", refspec); err != nil {
		if _, perr := c.out(ctx, "pull", "-q", "--rebase", "origin", pol.Branch); perr != nil {
			_, _ = c.out(ctx, "rebase", "--abort")
			return res, fmt.Errorf("%w: rejected, and pull --rebase failed: %v (the commit stays local)", ErrPush, perr)
		}
		res.Retried = true
		if _, err := c.out(ctx, "push", "-q", "origin", refspec); err != nil {
			return res, fmt.Errorf("%w: %v (the commit stays local)", ErrPush, err)
		}
	}
	res.Pushed = true
	return res, nil
}

// writeAndCommit writes the plan's files into the clone and commits them.
func (c Clone) writeAndCommit(ctx context.Context, p *plan) error {
	for _, rel := range p.order {
		dst := filepath.Join(c.Dir, filepath.FromSlash(rel))
		if _, err := fsio.CheckProjectFile(c.Dir, dst); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := c.writable(ctx, rel, dst); err != nil {
			return err
		}
		if err := fsio.WriteProjectFileMode(c.Dir, dst, []byte(p.files[rel]), 0o644); err != nil {
			return err
		}
	}
	if _, err := c.out(ctx, append([]string{"add", "--"}, lits(p.order)...)...); err != nil {
		return err
	}
	for _, rel := range p.deletes {
		if _, err := fsio.CheckProjectFile(c.Dir, filepath.Join(c.Dir, filepath.FromSlash(rel))); err != nil {
			return err
		}
		if _, err := c.out(ctx, "ls-files", "--error-unmatch", "--", lit(rel)); err != nil {
			// Not tracked (a stray the clone never committed): just delete it.
			if err := os.Remove(filepath.Join(c.Dir, filepath.FromSlash(rel))); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			continue
		}
		if _, err := c.out(ctx, "rm", "-q", "--", lit(rel)); err != nil {
			return err
		}
	}
	_, err := c.out(ctx, "commit", "-q", "-m", p.message)
	if err != nil {
		if m := err.Error(); strings.Contains(m, "ident") || strings.Contains(m, "auto-detect email") {
			return fmt.Errorf("%w: %v", ErrIdentity, err)
		}
	}
	return err
}

// rollback undoes a failed write by restoring only the plan's own paths: the
// ones HEAD tracks (written or deleted) come back from HEAD, the ones the plan
// created are unstaged and removed by exact path. Any other file in the clone,
// edited by hand or by a concurrent writer, is left as it is.
func (c Clone) rollback(ctx context.Context, p *plan) {
	var tracked []string
	for _, rel := range append(append([]string(nil), p.order...), p.deletes...) {
		dst := filepath.Join(c.Dir, filepath.FromSlash(rel))
		if _, err := fsio.CheckProjectFile(c.Dir, dst); err != nil {
			continue // a changed layout must not send cleanup outside the clone
		}
		if _, err := c.out(ctx, "cat-file", "-e", "HEAD:"+rel); err == nil {
			tracked = append(tracked, rel)
			continue
		}
		_, _ = c.out(ctx, "rm", "-q", "--cached", "--ignore-unmatch", "--", lit(rel))
		if fi, err := os.Lstat(dst); err == nil && fi.Mode().IsRegular() {
			_ = os.Remove(dst)
		}
	}
	if len(tracked) > 0 {
		_, _ = c.out(ctx, append([]string{"restore", "--source=HEAD", "--staged", "--worktree", "--"}, lits(tracked)...)...)
	}
	c.pruneEmptyDirs(p.order)
}

// pruneEmptyDirs removes the directories a failed write created for the
// plan's files, deepest first; a directory that still holds anything stays.
func (c Clone) pruneEmptyDirs(rels []string) {
	for _, rel := range rels {
		for d := filepath.Dir(filepath.FromSlash(rel)); d != "." && d != ""; d = filepath.Dir(d) {
			dst := filepath.Join(c.Dir, d)
			if _, err := fsio.CheckProjectFile(c.Dir, dst); err != nil {
				break
			}
			if fi, err := os.Lstat(dst); err != nil || !fi.IsDir() || os.Remove(dst) != nil {
				break
			}
		}
	}
}

func (c Clone) openPR(ctx context.Context, pol Policy, branch, title string) (string, error) {
	var url string
	var err error
	if c.NewForge == nil {
		err = errors.New("no forge injected (Env.NewForge is required for write: pr)")
	} else {
		var forge PROpener
		if forge, err = c.NewForge(ctx, c.Dir); err == nil {
			url, err = forge.OpenPR(ctx, pol.Branch, branch, title,
				"Opened by `rota knowledge` from the external knowledge base policy (write: pr).")
		}
	}
	if err != nil {
		return "", fmt.Errorf("%w: open PR: %w (branch %s is pushed)", ErrPush, err, branch)
	}
	return url, nil
}
