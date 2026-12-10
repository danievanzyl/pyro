// PROTOTYPE for #59: a throwaway spike, not production code.
// Usage: prototype-59 [--disk] ROOT -- CMD [ARGS...]
//   ROOT is a rootfs directory (virtio-fs root), or a raw ext4 image with --disk.
// The parent re-execs itself as a child that enters the VM (#60 D3),
// then reports the child's exit code and the wall time.
use std::ffi::{CString, c_char};
use std::process::{Command, exit};
use std::ptr;
use std::time::Instant;

fn cs(s: &str) -> CString {
    CString::new(s).unwrap()
}

fn check(name: &str, rc: i32) {
    if rc < 0 {
        eprintln!("[spike] {name} failed: {rc}");
        exit(200);
    }
}

fn main() {
    let args: Vec<String> = std::env::args().collect();
    if std::env::var_os("SPIKE_CHILD").is_none() {
        let t = Instant::now();
        let st = Command::new("/proc/self/exe")
            .args(&args[1..])
            .env("SPIKE_CHILD", "1")
            .status()
            .expect("spawn child");
        let ms = t.elapsed().as_millis();
        let code = st.code().unwrap_or(255);
        eprintln!("[spike] exit={code} wall={ms}ms");
        exit(code);
    }

    let mut i = 1;
    let disk = args.get(1).map(|a| a == "--disk").unwrap_or(false);
    if disk {
        i += 1;
    }
    let root = &args[i];
    let sep = args.iter().position(|a| a == "--").expect("need --");
    let cmd = &args[sep + 1..];

    unsafe {
        let lvl = std::env::var("SPIKE_LOG").ok().and_then(|v| v.parse().ok()).unwrap_or(1);
        krun::krun_set_log_level(lvl);
        let ctx = krun::krun_create_ctx();
        check("create_ctx", ctx);
        let ctx = ctx as u32;
        check("set_vm_config", krun::krun_set_vm_config(ctx, 1, 512));
        // --net none: no TSI, no virtio-net.
        check("disable_implicit_vsock", krun::krun_disable_implicit_vsock(ctx));
        if disk {
            let id = cs("root");
            let p = cs(root);
            check("add_disk2", krun::krun_add_disk2(ctx, id.as_ptr(), p.as_ptr(), 0, false));
            let dev = cs("/dev/vda");
            let fs = cs("ext4");
            check(
                "set_root_disk_remount",
                krun::krun_set_root_disk_remount(ctx, dev.as_ptr(), fs.as_ptr(), ptr::null()),
            );
        } else {
            let p = cs(root);
            check("set_root", krun::krun_set_root(ctx, p.as_ptr()));
        }
        if std::env::var_os("SPIKE_CONSOLE").is_some() {
            check("add_virtio_console_default", krun::krun_add_virtio_console_default(ctx, 0, 1, 2));
        }
        let wd = cs("/");
        check("set_workdir", krun::krun_set_workdir(ctx, wd.as_ptr()));
        let exe = cs(&cmd[0]);
        let argv: Vec<CString> = cmd[1..].iter().map(|a| cs(a)).collect();
        let mut argv_p: Vec<*const c_char> = argv.iter().map(|a| a.as_ptr()).collect();
        argv_p.push(ptr::null());
        let env = [cs("PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin")];
        let envp = [env[0].as_ptr(), ptr::null()];
        check("set_exec", krun::krun_set_exec(ctx, exe.as_ptr(), argv_p.as_ptr(), envp.as_ptr()));
        let rc = krun::krun_start_enter(ctx);
        eprintln!("[spike] start_enter returned {rc}");
        exit(201);
    }
}
