//! What a message box does as the user types: completing a CLI's `/` commands (the host's list, `list_agent_commands`) and
//! the Markdown keys. Offsets are bytes of the text.

use std::ops::Range;

use crate::proto::{AgentCommand, CommandDialog};

/// The command being typed, without its `/`: the box starts with one, and there is no space before the caret.
pub fn slash_query(text: &str, caret: usize) -> Option<&str> {
    text.get(..caret)?.strip_prefix('/').filter(|t| !t.contains(char::is_whitespace))
}

/// The commands that match what was typed, the best match first.
pub fn find_commands<'a>(commands: &'a [AgentCommand], typed: &str) -> Vec<&'a AgentCommand> {
    let q = typed.to_lowercase();
    let rank = |c: &AgentCommand| {
        let name = c.name.to_lowercase();
        Some(match () {
            () if q.is_empty() => 1,
            () if name == q => 0,
            () if name.starts_with(&q) => 1,
            () if c.aliases.iter().any(|a| a.to_lowercase().starts_with(&q)) => 2,
            // A plugin's command by its own name.
            () if name.split_once(':').is_some_and(|(_, own)| own.starts_with(&q)) => 3,
            () if name.contains(&q) => 4,
            // Shorter words are in too many descriptions.
            () if q.chars().count() >= 4 && c.description.to_lowercase().contains(&q) => 5,
            () => return None,
        })
    };
    let mut found: Vec<_> = commands.iter().filter_map(|c| Some((rank(c)?, c))).collect();
    found.sort_by(|(a, x), (b, y)| a.cmp(b).then_with(|| x.name.cmp(&y.name)));
    found.into_iter().map(|(_, c)| c).collect()
}

/// The box with the command's name in place of the one being typed, and where the caret goes.
pub fn complete(text: &str, command: &AgentCommand) -> (String, usize) {
    let rest = &text[text.find(char::is_whitespace).unwrap_or(text.len())..];
    let head = format!("/{}{}", command.name, if rest.is_empty() { " " } else { "" });
    let caret = head.len() + usize::from(rest.starts_with(' '));
    (head + rest, caret)
}

/// The command a text is, by its name or an alias, and what follows it.
pub fn command_in<'a, 't>(text: &'t str, commands: &'a [AgentCommand]) -> Option<(&'a AgentCommand, &'t str)> {
    let text = text.trim().strip_prefix('/')?;
    let (name, args) = text.split_once(char::is_whitespace).unwrap_or((text, ""));
    let same = |n: &String| n.eq_ignore_ascii_case(name);
    let command = commands.iter().find(|c| same(&c.name)).or_else(|| commands.iter().find(|c| c.aliases.iter().any(same)))?;
    Some((command, args.trim()))
}

/// Whether typing it opens a dialog in the agent's terminal, which the chat can't show.
pub fn opens_dialog(command: &AgentCommand, args: &str) -> bool {
    match command.dialog() {
        CommandDialog::Always => true,
        CommandDialog::Bare => args.is_empty(),
        _ => false,
    }
}

/// Replace `range` by `text`, then select `select` (of the new text).
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Edit {
    pub range: Range<usize>,
    pub text: String,
    pub select: Range<usize>,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Mark {
    Bold,
    Italic,
    Code,
}

/// The line `at` is on.
fn line_at(text: &str, at: usize) -> Range<usize> {
    let start = text[..at].rfind('\n').map_or(0, |i| i + 1);
    start..text[at..].find('\n').map_or(text.len(), |i| at + i)
}

/// A list item's start on a line: how long it is, and what starts the next item.
fn item(line: &str) -> Option<(usize, String)> {
    let trimmed = line.trim_start();
    let indent = &line[..line.len() - trimmed.len()];
    let digits = trimmed.bytes().take_while(u8::is_ascii_digit).count();
    let marker = match trimmed[digits..].chars().next()? {
        c @ ('.' | ')') if digits > 0 => format!("{}{c}", trimmed[..digits].parse::<u64>().ok()?.checked_add(1)?),
        c @ ('-' | '*' | '+') if digits == 0 => c.into(),
        _ => return None,
    };
    let after = &trimmed[digits + 1..];
    let body = after.trim_start();
    let gap = &after[..after.len() - body.len()];
    if gap.is_empty() {
        return None;
    }
    let boxed = ["[ ]", "[x]", "[X]"].iter().find_map(|b| body.strip_prefix(b)).filter(|r| r.starts_with(char::is_whitespace));
    let rest = boxed.map_or(body, str::trim_start);
    Some((line.len() - rest.len(), format!("{indent}{marker}{gap}{}", if boxed.is_some() { "[ ] " } else { "" })))
}

/// Enter on a list item: the next item, or on an empty one the end of the list. `None`: it is a plain Enter.
pub fn enter(text: &str, selected: &Range<usize>) -> Option<Edit> {
    if !selected.is_empty() {
        return None;
    }
    let at = selected.start;
    let line = line_at(text, at);
    let (start, next) = item(&text[line.clone()])?;
    if text[line.start + start..line.end].trim().is_empty() {
        return Some(Edit { select: line.start..line.start, range: line, text: String::new() });
    }
    (at >= line.start + start).then(|| {
        let text = format!("\n{next}");
        Edit { range: at..at, select: at + text.len()..at + text.len(), text }
    })
}

/// Tab, and with `out` Shift+Tab: moves the selected lines, or the list item the caret is on, by two spaces. `None`: the key
/// moves the focus, as elsewhere.
pub fn indent(text: &str, selected: &Range<usize>, out: bool) -> Option<Edit> {
    let first = line_at(text, selected.start);
    if selected.is_empty() && item(&text[first.clone()]).is_none() {
        return None;
    }
    // A selection that ends at the start of a line doesn't take that line in.
    let last = if selected.is_empty() || !text[..selected.end].ends_with('\n') { selected.end } else { selected.end - 1 };
    let range = first.start..line_at(text, last.max(selected.start)).end;
    let lines: Vec<String> =
        text[range.clone()].split('\n').map(|l| if out { l[l.bytes().take(2).take_while(|b| *b == b' ' || *b == b'\t').count()..].to_owned() } else { format!("  {l}") }).collect();
    let new = lines.join("\n");
    if new.len() == range.len() {
        return None;
    }
    let moved = |at: usize, by: usize| if out { at.saturating_sub(by) } else { at + by };
    let start = moved(selected.start, first.len().abs_diff(lines[0].len())).max(range.start);
    let end = if selected.is_empty() { start } else { moved(selected.end, range.len().abs_diff(new.len())).max(start) };
    Some(Edit { range, text: new, select: start..end })
}

/// Marks the selection, or takes the mark off; with nothing selected the caret goes between the marks.
pub fn mark(text: &str, selected: &Range<usize>, mark: Mark) -> Edit {
    let m = match mark {
        Mark::Bold => "**",
        Mark::Italic => "_",
        Mark::Code => "`",
    };
    let (n, inside) = (m.len(), &text[selected.clone()]);
    if !inside.is_empty() && text[..selected.start].ends_with(m) && text[selected.end..].starts_with(m) {
        return Edit { range: selected.start - n..selected.end + n, text: inside.into(), select: selected.start - n..selected.end - n };
    }
    // The marks are selected too. Only around one span: `**a** and **b**` is marked, not broken.
    if let Some(bare) = inside.strip_prefix(m).and_then(|i| i.strip_suffix(m)).filter(|i| !i.contains(m)) {
        return Edit { range: selected.clone(), text: bare.into(), select: selected.start..selected.start + bare.len() };
    }
    Edit { range: selected.clone(), text: format!("{m}{inside}{m}"), select: selected.start + n..selected.end + n }
}

/// Makes the selection a link's text, with the caret where the address goes.
pub fn link(text: &str, selected: &Range<usize>) -> Edit {
    let inside = &text[selected.clone()];
    let at = selected.start + if inside.is_empty() { 1 } else { inside.len() + 3 };
    Edit { range: selected.clone(), text: format!("[{inside}]()"), select: at..at }
}
