//! A list's order, held while the pointer or the keyboard is in it, so no row moves away from under a click: new rows go
//! to the end, gone ones leave, and the order updates once it is left.
use std::cell::RefCell;
use std::collections::HashMap;

use gpui_kit::*;

pub struct Held {
    /// The pointer is over the list.
    pub over: bool,
    /// The pointer is over the list of every lead, which counts only while that list is up: it gets no leave when a click
    /// takes it away.
    pub over_all: bool,
    /// Holds the keyboard's focus while it is on a row.
    pub focus: FocusHandle,
    /// The order each list was last drawn in.
    shown: RefCell<HashMap<String, Vec<String>>>,
}

impl Held {
    pub fn new(cx: &mut App) -> Self {
        Self { over: false, over_all: false, focus: cx.focus_handle(), shown: RefCell::default() }
    }

    /// Whether the orders are held now.
    pub fn holds(&self, window: &Window, cx: &App) -> bool {
        self.over || (window.last_input_was_keyboard() && self.focus.contains_focused(window, cx))
    }

    /// Puts `rows` of the list `list` in the order last drawn, while held, and remembers the order.
    pub fn keep<T>(&self, held: bool, list: &str, rows: &mut [T], id: impl Fn(&T) -> &str) {
        let mut shown = self.shown.borrow_mut();
        let last = shown.entry(list.to_owned()).or_default();
        if held {
            rows.sort_by_key(|r| last.iter().position(|l| l == id(r)).unwrap_or(usize::MAX));
        }
        *last = rows.iter().map(|r| id(r).to_owned()).collect();
    }
}
