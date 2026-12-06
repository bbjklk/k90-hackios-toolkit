# K90 HackiOS Toolkit

[简体中文](README.md) | **English**

> **This is not an independent iOS port. It is a Windows GUI deployment tool for [iola1999/hackios-redmi-k90-annibale](https://github.com/iola1999/hackios-redmi-k90-annibale).**
>
> The loader, XNU kernel, system volume, image assembly scripts and partitioning tools all come from the upstream project. This repository contains none of their binaries — the tool downloads them at runtime.

## What it is

A single Windows executable that turns the upstream project's command-line procedure into a clickable workflow.

The upstream user guide is written for an AI agent: it expects you to run dozens of `adb` / `fastboot` / `python` commands by hand, and to work around Windows-specific issues (7-Zip backslash handling, missing `os.fchmod`, console windows popping up on every subprocess).

This tool wraps all of that:

- No terminal, no command memorization
- Confirmation gates before every destructive step
- Read-back SHA-256 verification after each partition write
- Crash diagnostics bundle

**Everything it does, you could do by hand following the upstream guide.** It saves you from typos, not from the procedure.

## What it does not do

- Does not ship iOS files (IPSW is downloaded from Apple; the system image is built by upstream scripts)
- Does not ship phone firmware (modem, bluetooth, camera, Iris are read from your own device)
- Does not include upstream binaries
- Does not unlock your bootloader
- Does not bypass any security mechanism (no AVB, no vbmeta signing, no FairPlay)

## Requirements

**PC**: Windows 10/11 x64, Python 3.10+, 7-Zip 23+, adb / fastboot, ~30 GB free disk

**Phone**: REDMI K90 (`annibale`), bootloader unlocked, Magisk or KernelSU root

## ⚠️ This tool can brick your phone

It rewrites the GPT partition table, shrinks `/data` online, and writes to the `boot` partition. A power loss at the wrong moment means a 9008 recovery or a service centre visit.

**Back up before you start.** The tool writes backups to `backup\` and `carve\` — do not delete them.

Also note: the upstream iOS port is still experimental. Sound, cellular, Bluetooth, GPS and most sensors **do not work**. That is upstream's current state, not a defect of this tool.

## Read this first

The full documentation — features, safety mechanisms, step-by-step flow, and the complete risk disclosure — is in **[README.md (简体中文)](README.md)**. It is the authoritative version.

If you cannot read Chinese, the upstream project's [user guide](https://github.com/iola1999/hackios-redmi-k90-annibale/blob/main/docs/user-guide.md) is the procedure this tool automates.

## Support upstream

The actual porting work is done by [@iola1999](https://github.com/iola1999/hackios-redmi-k90-annibale). If you find this interesting, star that repository — that is where the real work happens.

## License

MIT. See [LICENSE](LICENSE).
