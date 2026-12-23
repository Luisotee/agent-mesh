//! Generates the client's Rust from the protobuf API: prost messages, and one typed method per `MeshService` action
//! a device may call, so a call the host would refuse for its actor class does not compile.

use std::collections::HashMap;
use std::fmt::Write as _;
use std::path::{Path, PathBuf};

use prost::Message as _;
use prost_reflect::{DescriptorPool, DynamicMessage, Value};

/// Messages that carry a credential: their `Debug` prints the name alone, so none ends up in a log.
const SECRET: &[&str] = &[
    "agentmesh.v1.HelloResponse",
    "agentmesh.v1.RedeemPairingRequest",
    "agentmesh.v1.RedeemPairingResponse",
    "agentmesh.v1.CreatePairingResponse",
    "agentmesh.v1.PairBrowserRequest",
    "agentmesh.v1.PairBrowserResponse",
    "agentmesh.v1.OpenTerminalResponse",
    "agentmesh.v1.SetSecretRequest",
    "agentmesh.v1.SetAccountKeyRequest",
    "agentmesh.v1.ConnectConnectorRequest",
    "agentmesh.v1.FinishConnectorRequest",
    "agentmesh.v1.AddHostRequest",
    "agentmesh.v1.RegisterPushRequest",
    "agentmesh.v1.MintLeaseResponse",
    "agentmesh.v1.HoldLeaseRequest",
    "agentmesh.v1.CreateGuestRunResponse",
];

/// Writes that carry a large file: the host checks their expiry once all of it arrived.
const UPLOADS: &[&str] = &["AddAttachment", "AddRecordingFile", "AddRecordingSegment"];

const FILES: &[&str] = &["agentmesh/v1/mesh.proto", "agentmesh/v1/pairing.proto", "agentmesh/term/v1/term.proto"];

/// What the generator needs to know of one RPC beyond what prost-build says.
struct Rpc {
    device: bool,
    has_meta: bool,
}

struct Calls {
    rpcs: HashMap<String, Rpc>,
}

impl prost_build::ServiceGenerator for Calls {
    fn generate(&mut self, service: prost_build::Service, buf: &mut String) {
        if service.proto_name != "MeshService" {
            return;
        }
        buf.push_str("/// Every `MeshService` action a device may call. A write without a `meta` gets one.\nimpl crate::rpc::Mesh {\n");
        for m in &service.methods {
            let rpc = &self.rpcs[&m.proto_name];
            if !rpc.device {
                continue;
            }
            for line in m.comments.leading.iter().flat_map(|c| c.lines()) {
                let _ = writeln!(buf, "    ///{}{}", if line.starts_with(' ') || line.is_empty() { "" } else { " " }, line.trim_end());
            }
            let (kind, call) = if m.server_streaming { ("crate::rpc::Stream", "stream") } else { ("crate::rpc::Call", "unary") };
            let mutable = if rpc.has_meta { "mut " } else { "" };
            let _ = writeln!(buf, "    pub fn {}(&self, {mutable}request: {}) -> {kind}<{}> {{", m.name, m.input_type, m.output_type);
            if rpc.has_meta {
                let meta = if UPLOADS.contains(&m.proto_name.as_str()) { "upload_meta" } else { "meta" };
                let _ = writeln!(buf, "        request.meta.get_or_insert_with(crate::rpc::{meta});");
            }
            let _ = writeln!(buf, "        self.{call}(\"{}\", &request)\n    }}", m.proto_name);
        }
        buf.push_str("}\n");
    }
}

fn device_may_call(options: &DynamicMessage, pool: &DescriptorPool) -> bool {
    let action = pool.get_extension_by_name("agentmesh.v1.action").expect("the action option");
    let class = pool.get_enum_by_name("agentmesh.v1.ActorClass").expect("ActorClass");
    let device = class.get_value_by_name("ACTOR_CLASS_DEVICE").expect("ACTOR_CLASS_DEVICE").number();
    let value = options.get_extension(&action);
    let Some(action) = value.as_message() else { return false };
    let actors = action.get_field_by_name("actors");
    actors.as_deref().and_then(Value::as_list).is_some_and(|l| l.iter().any(|a| a.as_enum_number() == Some(device)))
}

fn main() -> Result<(), Box<dyn std::error::Error>> {
    let args: Vec<PathBuf> = std::env::args_os().skip(1).map(PathBuf::from).collect();
    let [proto, out] = args.as_slice() else {
        return Err("usage: agent-mesh-codegen <proto dir> <out dir>".into());
    };
    let mut compiler = protox::Compiler::new([proto])?;
    compiler.include_imports(true).include_source_info(true).open_files(FILES)?;
    let pool = compiler.descriptor_pool();
    let service = pool.get_service_by_name("agentmesh.v1.MeshService").ok_or("no MeshService")?;
    let rpcs = service
        .methods()
        .map(|m| {
            let rpc = Rpc { device: device_may_call(&m.options(), &pool), has_meta: m.input().get_field_by_name("meta").is_some() };
            (m.name().to_owned(), rpc)
        })
        .collect();
    let set = descriptor_set(&compiler)?;

    std::fs::create_dir_all(out)?;
    let mut config = prost_build::Config::new();
    config.out_dir(out).bytes(["."]).btree_map(["."]).skip_debug(SECRET).service_generator(Box::new(Calls { rpcs }));
    // Comments of the API are prose for people: rustdoc would read their indented lines as code to run.
    config.compile_fds(set)?;
    for name in SECRET {
        append_debug(out, name)?;
    }
    Ok(())
}

/// prost-build and protox may use different builds of prost-types: hand the set over as bytes.
fn descriptor_set(compiler: &protox::Compiler) -> Result<prost_types::FileDescriptorSet, Box<dyn std::error::Error>> {
    Ok(prost_types::FileDescriptorSet::decode(compiler.encode_file_descriptor_set().as_slice())?)
}

fn append_debug(out: &Path, name: &str) -> std::io::Result<()> {
    let (package, message) = name.rsplit_once('.').expect("a package");
    let file = out.join(format!("{package}.rs"));
    let mut text = std::fs::read_to_string(&file)?;
    let _ =
        write!(text, "impl ::core::fmt::Debug for {message} {{\n    fn fmt(&self, f: &mut ::core::fmt::Formatter<'_>) -> ::core::fmt::Result {{\n        f.write_str(\"{message}(..)\")\n    }}\n}}\n");
    std::fs::write(file, text)
}
