mod assets;
mod card;
mod look;
mod marks;
mod parts;
mod rail;
mod shell;
mod sidebar;
mod theme;
mod top_bar;

use agent_mesh_client::{Client, Config};
use gpui_kit::component::TitleBar;
use gpui_kit::*;

fn main() {
    let started = Config::from_env(env!("CARGO_PKG_VERSION")).and_then(Client::start);
    let (client, _events) = match started {
        Ok(started) => started,
        Err(e) => {
            eprintln!("agent-mesh: {e}");
            std::process::exit(1);
        }
    };
    gpui_kit::application()
        .with_assets(assets::Assets)
        .run(move |cx| {
            if let Err(e) = assets::add_fonts(cx) {
                eprintln!("agent-mesh: the built-in fonts did not load: {e}");
            }
            gpui_kit::init(cx);
            theme::apply(cx);
            let options = WindowOptions {
                titlebar: Some(TitlebarOptions {
                    title: Some("agent-mesh".into()),
                    ..TitleBar::title_bar_options()
                }),
                window_bounds: Some(WindowBounds::centered(None, size(px(1440.), px(900.)), cx)),
                window_min_size: Some(size(px(1120.), px(720.))),
                app_id: Some("dev.agentmesh.app".into()),
                ..TitleBar::window_options()
            };
            gpui_kit::open_window(options, cx, |window, cx| {
                let shell = cx.new(|cx| shell::Shell::new(client, cx));
                shell.read(cx).focus.clone().focus(window, cx);
                shell
            })
            .detach_and_log_err(cx);
        });
}
