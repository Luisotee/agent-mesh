//! "Make room for local models", under Settings › Local engines: what holds memory on the host's computer, what may be
//! closed for a model, and the question up now.

use agent_mesh_client::proto::{GetLocalMemoryResponse, MemoryAnswer, MemoryChoice, MemoryClass, MemoryHolder, MemoryProgramAnswer, MemoryPromptChoice, MemoryPromptKind, set_local_memory_request};
use agent_mesh_client::t;
use gpui_kit::assets::IconName;
use gpui_kit::component::menu::{DropdownMenu as _, PopupMenuItem};
use gpui_kit::*;

use super::kit::{self, Row};

type Set = set_local_memory_request::Set;

/// The section's rows. `set` sends one answer and reads the list again.
pub(super) fn section<V: 'static>(memory: Option<&GetLocalMemoryResponse>, set: fn(&mut V, Set, &mut Window, &mut Context<V>), cx: &mut Context<V>) -> Option<AnyElement> {
    let memory = memory?;
    if memory.holders.is_empty() && memory.prompt.is_none() && memory.games_kept.is_empty() && memory.off_for_game.is_empty() {
        return None;
    }
    let me = cx.entity();
    let button = |id: String, text: String, say: Set, cx: &App| {
        let me = me.clone();
        kit::button(SharedString::from(id), text, None, cx).on_click(move |_, window, cx| me.update(cx, |this, cx| set(this, say.clone(), window, cx))).into_any_element()
    };
    let mut rows: Vec<AnyElement> = Vec::new();

    if let Some(prompt) = &memory.prompt {
        let choose = |choice: MemoryChoice, text: String, cx: &App| {
            button(format!("memory-{}", choice as i32), text, Set::Choice(MemoryPromptChoice { prompt_id: prompt.id.clone(), choice: choice as i32 }), cx)
        };
        let row = if prompt.kind == MemoryPromptKind::Game as i32 {
            Row::new(IconName::TriangleAlert, t!("A game started"), cx)
                .line(t!("{model} is turned off in 1 minute to free the graphics card.", model = prompt.model))
                .action(choose(MemoryChoice::Keep, t!("Keep it running").to_owned(), cx))
                .action(button("memory-never".to_owned(), t!("Never stop for {game}", game = prompt.game), Set::KeepGame(prompt.game.clone()), cx))
        } else {
            Row::new(IconName::TriangleAlert, t!("{model} needs {mib} MB more", model = prompt.model, mib = prompt.short_mib), cx)
                .action(choose(MemoryChoice::Close, t!("Close {name}", name = prompt.holder_name), cx))
                .action(choose(MemoryChoice::Move, t!("Move it now").to_owned(), cx))
                .action(choose(MemoryChoice::Wait, t!("Wait for it").to_owned(), cx))
        };
        rows.push(row.build(cx));
    }
    if !memory.off_for_game.is_empty() {
        let game = memory.off_for_game.clone();
        let never = button("memory-off-never".to_owned(), t!("Never stop for {game}", game = game), Set::KeepGame(game.clone()), cx);
        rows.push(Row::new(IconName::Play, t!("The local models are off for {game}", game = game), cx).line(t!("They can start again 5 minutes after it closes")).action(never).build(cx));
    }
    if !memory.app_here {
        rows.push(kit::nothing(t!("Only agent-mesh's own things are freed until the desktop app runs on that computer."), cx));
    }

    let mut holders: Vec<&MemoryHolder> = memory.holders.iter().filter(|h| h.class() != MemoryClass::System).collect();
    holders.sort_by_key(|h| (h.class(), h.answer() != MemoryAnswer::Always, std::cmp::Reverse(h.gpu_mib + h.ram_mib)));
    for h in holders {
        let mut row = Row::new(IconName::Cpu, h.name.clone(), cx).line(used(h));
        row = match h.class() {
            MemoryClass::Own => row.line(t!("agent-mesh frees this by itself")),
            MemoryClass::Person => row.line(t!("Only you can turn this off: {where}", r#where = h.r#where)),
            _ => {
                if h.closed {
                    row = row.line(t!("Closed to make room; it comes back when the model stops")).action(button(
                        format!("back-{}", h.key),
                        t!("Turn it back on").to_owned(),
                        Set::Reopen(h.key.clone()),
                        cx,
                    ));
                }
                row.action(answer(h, set, &me, cx))
            }
        };
        rows.push(row.build(cx));
    }
    let system: Vec<&str> = memory.holders.iter().filter(|h| h.class() == MemoryClass::System).map(|h| h.name.as_str()).collect();
    if !system.is_empty() {
        rows.push(Row::new(IconName::Lock, t!("Never touched"), cx).line(system.join(", ")).build(cx));
    }
    for game in &memory.games_kept {
        let forget = button(format!("forget-{game}"), t!("Forget").to_owned(), Set::ForgetGame(game.clone()), cx);
        rows.push(Row::new(IconName::Play, game.clone(), cx).line(t!("The model keeps running during this game")).action(forget).build(cx));
    }
    Some(kit::section(t!("Make room for local models"), None, None, rows, cx))
}

fn used(h: &MemoryHolder) -> String {
    let graphics = if h.returned_mib > 0 {
        t!("gives back {mib} MB of graphics memory", mib = h.returned_mib)
    } else if h.gpu_mib > 0 {
        t!("{mib} MB of graphics memory", mib = h.gpu_mib)
    } else {
        String::new()
    };
    let ordinary = if h.ram_mib > 0 { t!("{mib} MB of memory", mib = h.ram_mib) } else { String::new() };
    [graphics, ordinary].into_iter().filter(|s| !s.is_empty()).collect::<Vec<_>>().join(", ")
}

fn answer<V: 'static>(h: &MemoryHolder, set: fn(&mut V, Set, &mut Window, &mut Context<V>), me: &Entity<V>, cx: &App) -> AnyElement {
    let word = |a: MemoryAnswer| match a {
        MemoryAnswer::Always => t!("Always close").to_owned(),
        MemoryAnswer::Never => t!("Never close").to_owned(),
        _ => t!("Ask first").to_owned(),
    };
    let (me, key, at) = (me.clone(), h.key.clone(), h.answer());
    kit::button(SharedString::from(format!("answer-{key}")), word(at), Some(IconName::ChevronDown), cx)
        .dropdown_menu(move |mut menu, _, _| {
            for choice in [MemoryAnswer::Ask, MemoryAnswer::Always, MemoryAnswer::Never] {
                let (me, key) = (me.clone(), key.clone());
                menu = menu.item(PopupMenuItem::new(word(choice)).checked(choice == at).on_click(move |_, window, cx| {
                    let say = Set::Answer(MemoryProgramAnswer { key: key.clone(), answer: choice as i32 });
                    me.update(cx, |this, cx| set(this, say, window, cx));
                }));
            }
            menu
        })
        .into_any_element()
}
