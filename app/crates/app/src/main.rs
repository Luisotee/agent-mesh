// A window's program on Windows: no console opens beside it.
#![cfg_attr(not(debug_assertions), windows_subsystem = "windows")]

mod assets;
mod background;
mod bell;
mod card;
mod cards;
mod chat_view;
mod composer;
mod defaults;
mod entries;
mod events;
mod files;
mod find;
mod first;
mod limits;
mod look;
mod marks;
mod menu;
mod model_list;
mod more;
mod new_lead;
mod operator;
mod pages;
mod palette;
mod pan;
mod parts;
mod picker;
mod place;
mod projects;
mod rail;
mod rewind;
mod right;
mod shell;
mod sidebar;
mod slash;
mod terminal_view;
mod theme;
mod toast;
mod top_bar;
mod tray;
mod voice;
mod welcome;

use agent_mesh_client::{Client, Config, PairingLink};

/// app/scripts/package.sh stamps the release's version, which the updates compare with.
const VERSION: &str = match option_env!("AGENT_MESH_APP_VERSION") {
    Some(version) => version,
    None => env!("CARGO_PKG_VERSION"),
};

/// Its own while it is installed beside today's desktop app (app/packaging).
const APP_ID: &str = "dev.agentmesh.app";
const NAME: &str = "agent-mesh Next";

fn main() {
    let text = std::env::args().skip(1).rev().find(|a| PairingLink::parse(a).is_ok());
    let link = text.as_deref().and_then(|t| PairingLink::parse(t).ok());
    let started = Config::from_env(VERSION).and_then(|config| {
        // One app at a time: a second start hands over its link and ends.
        if config.already_runs(text.as_deref()) {
            return Ok(None);
        }
        Client::start(config).map(Some)
    });
    let (client, events) = match started {
        Ok(Some(started)) => started,
        Ok(None) => return,
        Err(e) => {
            eprintln!("agent-mesh: {e}");
            std::process::exit(1);
        }
    };
    gpui_kit::application().with_assets(assets::Assets).run(move |cx| {
        if let Err(e) = assets::add_fonts(cx) {
            eprintln!("agent-mesh: the built-in fonts did not load: {e}");
        }
        gpui_kit::init(cx);
        // Windows drops the notifications of a program without a name.
        cx.set_app_identity(APP_ID, NAME);
        theme::apply(theme::RAIL, cx);
        let quit = client.clone();
        cx.on_app_quit(move |_| {
            quit.quit();
            async {}
        })
        .detach();
        palette::bind_keys(cx);
        slash::bind_keys(cx);
        background::start(client, events, link, cx);
    });
}
