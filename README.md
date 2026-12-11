<p align="center">
  <img src="packaging/icons/plypad-files-128.png" width="96" height="96" alt="Plypad Files">
</p>

<h1 align="center">Plypad Files</h1>

<p align="center">
  <b>A folder on your computer, open from any browser.</b><br>
  Direct encrypted connection. No port forwarding. Free.
</p>

<p align="center">Windows · macOS · Linux</p>

<p align="center">
  <img src="docs/demo.webp" alt="Plypad Files open in a browser on a computer and on a phone">
</p>

---

Plypad Files lets you reach your files from any device through a browser.

Plypad Files makes one folder on your computer available over the internet through a peer-to-peer
connection, so you can browse, download and upload files.

- **Direct.** Files travel straight between the browser and your computer over an encrypted WebRTC
  connection. plypad.com signs you in and helps the two sides find each other. It does not receive your files.
- **No relay.** If the two networks cannot connect directly, the folder is not reachable. Plypad Files does
  not route files through another machine.
- **Closed to your network.** The app listens on `127.0.0.1` only. Other devices on your network cannot
  reach the folder, and no port is opened.
- **Chat with your files.** A Chat tab works with models on your computer or with a provider you choose.

## Chat

The Chat tab talks to models that run on your computer through [Ollama](https://ollama.com), or to cloud
models from any OpenAI-compatible provider with your own API key.

- **Local models.** Pick a model in the app and it downloads it from the Ollama library or from Hugging Face.
  On Windows the app can also install Ollama.
- **Access you control.** By default the model can read the Plypad folder. Changing files and access to
  other folders are separate switches, and they can be turned on only on the computer itself.
- **Asks first.** The model shows each change and waits for your answer, unless you allow automatic changes
  for that folder. A copy of every file it changes is kept on the computer.
- **Cloud models are opt-in.** They stay off until you switch them on, on the computer. Your API key is
  stored on the computer and sent only to that provider. File access for cloud models is a separate switch.

<p align="center">
  <img src="docs/chat-answer.webp" alt="The Chat tab: the model finds the meeting notes in the Plypad folder, reads them and lists the action items">
</p>

<p align="center">
  <img src="docs/chat-approve.webp" alt="The Chat tab: the model asks for permission before it changes todo.md">
</p>

## How it works

```mermaid
flowchart LR
    B["Browser on any device"] <-->|"WebRTC, encrypted, direct"| E["Engine<br/>plypod_agent"]
    E <-->|"127.0.0.1"| L["Launcher<br/>web UI, files, Chat"]
    L <--> F[("Your folder")]
    B -.->|"sign-in, connection setup"| P["plypad.com"]
    E -.->|"connection setup"| P
```

| Part | What it does |
|---|---|
| `launcher/` | The desktop app. Serves the folder and the web UI on `127.0.0.1`, shows the tray icon and runs the Chat tab. |
| `engine/` | The connection engine (`plypod_agent`). Signs in to plypad.com, accepts WebRTC connections from your browser and passes their requests to the launcher. |
| `packaging/` | Installers for Linux (shell installer and archives), Windows (Inno Setup) and macOS (app and disk image), and the app icons. |
| `tools/clean_web.py` | Removes comments from the web UI before it is embedded in a build. |

## Install

**Windows (x86-64) and macOS (Apple Silicon and Intel).** Installers are available on
[plypad.com](https://plypad.com) or here:
[Windows](../../releases/latest/download/PlypadFiles-Setup.exe) ·
[macOS](../../releases/latest/download/PlypadFiles.dmg)

**Linux (x86-64 and ARM64).**

```sh
bash plypad-files-installer-amd64.sh
```

**After installing,** open <http://127.0.0.1:8777> on the computer and link it to your plypad.com account.
Then open plypad.com on any device and sign in.

## Privacy

Your files, folder listings and chat messages travel only over the direct connection between your browser
and your computer. Chat messages go to a cloud provider only when you use a cloud model. plypad.com keeps
your account and the list of computers linked to it, and passes connection setup messages between them.
Full policy: [plypad.com/terms](https://plypad.com/terms/).

## Security

Please report vulnerabilities privately. See [SECURITY.md](SECURITY.md).

## License

Plypad Files is free software under the [GNU Affero General Public License v3.0](LICENSE), with
additional terms in [NOTICE](NOTICE): a copy or a work based on this code must keep
"Powered by Plypad (plypad.com)" in its source files and in its user interface.

To use the code without the AGPL obligations, a commercial license is available: contact@plypad.com.

## Trademarks

The Plypad name and logo are not covered by the code license.

## Third-party software

See [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
