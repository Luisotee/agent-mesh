//! The forms of the prompts the host holds for the user: an agent's questions, and an MCP server's form.

use std::collections::{BTreeMap, HashMap};

use crate::proto::{ElicitationField, ElicitationValue, PromptAnswer, PromptQuestion};

/// The answers being given to an agent's questions, by question.
#[derive(Clone, Debug, Default, PartialEq)]
pub struct Answers(BTreeMap<String, PromptAnswer>);

impl Answers {
    fn of(&mut self, q: &PromptQuestion) -> &mut PromptAnswer {
        self.0.entry(q.question.clone()).or_insert_with(|| PromptAnswer { question: q.question.clone(), ..Default::default() })
    }

    pub fn get(&self, q: &PromptQuestion) -> Option<&PromptAnswer> {
        self.0.get(&q.question)
    }

    /// Picks an option: the only one, or with a question that takes several, one more or one less.
    pub fn pick(&mut self, q: &PromptQuestion, label: &str) {
        let a = self.of(q);
        if !q.multi_select {
            a.other.clear();
            a.labels = vec![label.into()];
        } else if let Some(i) = a.labels.iter().position(|l| l == label) {
            a.labels.remove(i);
        } else {
            a.labels.push(label.into());
        }
    }

    /// Writes an answer of the user's own: in place of an option, or with those picked when the question takes several.
    pub fn write(&mut self, q: &PromptQuestion, text: &str) {
        let a = self.of(q);
        if !q.multi_select && !text.trim().is_empty() {
            a.labels.clear();
        }
        a.other = text.into();
    }

    /// The answers to send, once every question has one.
    pub fn done(&self, questions: &[PromptQuestion]) -> Option<Vec<PromptAnswer>> {
        let answer = |q| self.get(q).map(|a| PromptAnswer { other: a.other.trim().into(), ..a.clone() }).filter(|a| !a.labels.is_empty() || !a.other.is_empty());
        questions.iter().map(answer).collect()
    }
}

/// The answers an agent got to its questions, from its tool's result (`… "Q"="A", "Q"="A". …`), by question. Empty when it
/// has another shape, a dismissed question's say: then show the text itself.
pub fn answers_in<'a>(result: &'a str, questions: &'a [PromptQuestion]) -> HashMap<&'a str, &'a str> {
    let answer = |q: &'a PromptQuestion| {
        let start = format!("\"{}\"=\"", q.question);
        let text = &result[result.find(&start)? + start.len()..];
        // It ends where the next pair starts, or at the closing quote of the last.
        let next = questions.iter().filter_map(|o| text.find(&format!("\", \"{}\"=\"", o.question))).min();
        Some((q.question.as_str(), &text[..next.or_else(|| text.rfind("\". ")).or_else(|| text.rfind('"'))?]))
    };
    questions.iter().filter_map(answer).collect()
}

/// The values of a form being filled in, by field: one, or the options of a field that takes several.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Form(pub BTreeMap<String, Vec<String>>);

impl Form {
    /// The form as the server's defaults have it.
    pub fn new(fields: &[ElicitationField]) -> Self {
        let start = |f: &ElicitationField| if f.defaults.is_empty() && f.r#type == "boolean" { vec!["false".into()] } else { f.defaults.clone() };
        Self(fields.iter().map(|f| (f.name.clone(), start(f))).collect())
    }

    /// The values to send, once every field that needs one has it. The host checks the types and the limits.
    pub fn done(&self, fields: &[ElicitationField]) -> Option<Vec<ElicitationValue>> {
        let mut values = Vec::new();
        for f in fields {
            let given: Vec<String> = self.0.get(&f.name).into_iter().flatten().filter(|v| !v.trim().is_empty()).cloned().collect();
            if !given.is_empty() {
                values.push(ElicitationValue { name: f.name.clone(), values: given });
            } else if f.required {
                return None;
            }
        }
        Some(values)
    }
}
/// The answers Claude recorded for a question call, from its result (`Your questions have been answered: "Q"="A", …`
/// from the terminal, `The user answered: "Q"="A", …` from an app), by question text. Empty when the text has no such
/// pairs (a dismissed question, a result in another shape): the caller shows the text itself. The web's
/// `answersFromResult`.
pub fn answers_from_result(text: &str, questions: &[PromptQuestion]) -> HashMap<String, String> {
    let pair = |q: &PromptQuestion| format!("\"{}\"=\"", q.question);
    let mut out = HashMap::new();
    for q in questions {
        let Some(at) = text.find(&pair(q)) else { continue };
        let rest = &text[at + pair(q).len()..];
        // The answer ends at the `", ` that starts the next pair, or at the closing quote of the last.
        let next = questions.iter().filter_map(|o| rest.find(&format!("\", {}", pair(o)))).min();
        let end = next.or_else(|| rest.rfind("\". ")).or_else(|| rest.rfind('"')).unwrap_or(rest.len());
        out.insert(q.question.clone(), rest[..end].to_owned());
    }
    out
}
