//! The Windows program's icon and version details (app/packaging/windows/app.rc). GPUI embeds the manifest.

fn main() {
    let folder = "../../packaging/windows";
    println!("cargo:rerun-if-changed={folder}/app.rc");
    println!("cargo:rerun-if-changed={folder}/icon.ico");
    println!("cargo:rerun-if-env-changed=AGENT_MESH_APP_VERSION");
    if std::env::var("CARGO_CFG_TARGET_OS").as_deref() != Ok("windows") {
        return;
    }
    let version = std::env::var("AGENT_MESH_APP_VERSION").unwrap_or_else(|_| env!("CARGO_PKG_VERSION").into());
    let numbers: Vec<&str> = version.split(['.', '-']).take(3).collect();
    let macros = [format!("VERSION={version}"), format!("NUMBERS={},0", numbers.join(","))];
    embed_resource::compile(format!("{folder}/app.rc"), macros).manifest_optional().expect("the resource compiler failed on app.rc");
}
