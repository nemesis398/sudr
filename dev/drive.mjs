// SPDX-License-Identifier: AGPL-3.0-or-later
// drive.mjs: a small client for the Chrome DevTools Protocol.
//
// The browser that the chrome-devtools MCP drives is headless and connected
// over a pipe: no port, no clipboard, and the pages of the house have a
// content security policy that lets a page talk to nothing but itself. So a
// password cannot get into that browser without ending up in the transcript.
//
// This browser has a port. A secret goes from the clipboard into the page
// here, and neither the transcript nor the chat ever holds it.
//
// The browser it drives is a Helium (or a Chromium) that was started with a
// debug port of its own:
//
//   helium --remote-debugging-port=9444 --user-data-dir=/tmp/sudr-profile
//
// The port is read from CDP_PORT and is 9444 by default.
//
//   node drive.mjs <command> [argument...]
//
//   goto <url>                 open the url in the tab
//   text                       the text of the page
//   eval <javascript>          run javascript and print what it gives back
//   click <selector>           click the first element that matches
//   fill <selector> <text>     put a text into a field
//   fillclipboard <selector>   put what is in the clipboard into a field
//   typeclipboard              type what is in the clipboard into the focused
//                              field: the secret stays out of the transcript
//   upload <selector> <file>   put a file into a file field
//   wait <javascript> [ms]     wait until the javascript is true
//   download <url> <folder>    download a file into the folder
//   shot <file>                a picture of the page
//   cookies <file>             the cookies of the browser, into the file
import { execFileSync } from "node:child_process";
import { writeFileSync } from "node:fs";

const PORT = process.env.CDP_PORT || "9444";
const BASE = `http://127.0.0.1:${PORT}`;

// The tab that the commands work on: the first page of the browser.
async function theTab() {
  const list = await (await fetch(`${BASE}/json/list`)).json();
  const tab = list.find((t) => t.type === "page");
  if (!tab) {
    throw new Error("the browser has no page");
  }
  return tab;
}

// A session is a websocket to one tab. Every command opens one, does its
// thing and closes it again: the browser keeps the state, not the session.
class Session {
  constructor(ws) {
    this.ws = ws;
    this.next = 1;
    this.waiting = new Map();
    ws.addEventListener("message", (event) => {
      const msg = JSON.parse(event.data);
      const waiter = this.waiting.get(msg.id);
      if (!waiter) {
        return;
      }
      this.waiting.delete(msg.id);
      if (msg.error) {
        waiter.reject(new Error(msg.error.message));
        return;
      }
      waiter.resolve(msg.result);
    });
  }

  send(method, params = {}) {
    const id = this.next++;
    return new Promise((resolve, reject) => {
      this.waiting.set(id, { resolve, reject });
      this.ws.send(JSON.stringify({ id, method, params }));
    });
  }
}

async function open() {
  const tab = await theTab();
  const ws = new WebSocket(tab.webSocketDebuggerUrl);
  await new Promise((resolve, reject) => {
    ws.addEventListener("open", resolve, { once: true });
    ws.addEventListener("error", reject, { once: true });
  });
  const session = new Session(ws);
  await session.send("Page.enable");
  await session.send("Runtime.enable");
  await session.send("DOM.enable");
  await session.send("Network.enable");
  return session;
}

// run does one command and prints what it gives back.
async function run(argv) {
  const [command, ...rest] = argv;
  const session = await open();
  try {
    switch (command) {
      case "goto": {
        await session.send("Page.navigate", { url: rest[0] });
        // The page answers when it is there: the load event.
        await new Promise((resolve) => setTimeout(resolve, 1200));
        console.log("at", rest[0]);
        break;
      }
      case "text": {
        const out = await evaluate(session, "document.body.innerText");
        console.log(out);
        break;
      }
      case "eval": {
        const out = await evaluate(session, rest.join(" "));
        console.log(typeof out === "string" ? out : JSON.stringify(out));
        break;
      }
      case "click": {
        const out = await evaluate(session, `(() => {
          const el = document.querySelector(${JSON.stringify(rest[0])});
          if (!el) return "no element";
          el.click();
          return "clicked";
        })()`);
        console.log(out);
        break;
      }
      case "fill": {
        const [selector, value] = rest;
        const out = await evaluate(session, `(() => {
          const el = document.querySelector(${JSON.stringify(selector)});
          if (!el) return "no element";
          const setter = Object.getOwnPropertyDescriptor(Object.getPrototypeOf(el), "value").set;
          setter.call(el, ${JSON.stringify(value)});
          el.dispatchEvent(new Event("input", {bubbles: true}));
          el.dispatchEvent(new Event("change", {bubbles: true}));
          el.focus();
          return "filled";
        })()`);
        console.log(out);
        break;
      }
      case "fillclipboard": {
        // The text comes from the clipboard, so that a password never goes
        // through the command line and never lands in the transcript.
        const text = clipboard();
        const out = await evaluate(session, `(() => {
          const el = document.querySelector(${JSON.stringify(rest[0])});
          if (!el) return "no element";
          const setter = Object.getOwnPropertyDescriptor(Object.getPrototypeOf(el), "value").set;
          setter.call(el, ${JSON.stringify(text)});
          el.dispatchEvent(new Event("input", {bubbles: true}));
          el.dispatchEvent(new Event("change", {bubbles: true}));
          return "filled";
        })()`);
        console.log(out, text.length, "characters");
        break;
      }
      case "typeclipboard": {
        // The text comes from the clipboard and never from the command line.
        const text = clipboard();
        const out = await evaluate(session, `(() => {
          const el = document.activeElement;
          if (!el || el.tagName !== "INPUT") return "no focused field";
          return "focused";
        })()`);
        if (out !== "focused") {
          console.log(out);
          break;
        }
        await session.send("Input.insertText", { text });
        console.log("typed", text.length, "characters");
        break;
      }
      case "upload": {
        const [selector, file] = rest;
        const out = await evaluate(session, `(() => {
          const el = document.querySelector(${JSON.stringify(selector)});
          if (!el) return "no element";
          return "found";
        })()`);
        if (out !== "found") {
          console.log(out);
          break;
        }
        // The element has to be known to the DOM agent to take the file.
        const { result } = await session.send("Runtime.evaluate", {
          expression: `document.querySelector(${JSON.stringify(selector)})`,
        });
        await session.send("DOM.setFileInputFiles", { files: [file], objectId: result.objectId });
        // The page listens for the change, so it has to be told.
        await evaluate(session, `(() => {
          const el = document.querySelector(${JSON.stringify(selector)});
          el.dispatchEvent(new Event("change", {bubbles: true}));
          return "changed";
        })()`);
        console.log("uploaded", file);
        // The foot says how far the file is on its way: the text is read
        // while it goes, so that the percentage is seen and not only the
        // end of the upload.
        let seen = await evaluate(session, "document.getElementById('foot').innerText");
        for (let i = 0; i < 40; i++) {
          const foot = await evaluate(session, "document.getElementById('foot').innerText");
          if (foot && foot !== seen) {
            seen = foot;
            console.log("the foot says:", foot);
            if (rest[2]) {
              const { data } = await session.send("Page.captureScreenshot", { format: "png" });
              writeFileSync(rest[2], Buffer.from(data, "base64"));
              console.log("wrote", rest[2]);
              break;
            }
          }
          await new Promise((resolve) => setTimeout(resolve, 100));
        }
        break;
      }
      case "wait": {
        const [code, ms] = rest;
        const until = Date.now() + Number(ms || 30000);
        for (;;) {
          const out = await evaluate(session, code);
          if (out) {
            console.log(out);
            break;
          }
          if (Date.now() > until) {
            console.log("the wait is over");
            break;
          }
          await new Promise((resolve) => setTimeout(resolve, 250));
        }
        break;
      }
      case "download": {
        // The browser writes the file into the folder, and the name comes
        // from the answer of the server.
        const folder = rest[1] || "/tmp";
        await session.send("Page.setDownloadBehavior", {
          behavior: "allow",
          downloadPath: folder,
        });
        await session.send("Browser.setDownloadBehavior", {
          behavior: "allow",
          downloadPath: folder,
          eventsEnabled: true,
        });
        await session.send("Page.navigate", { url: rest[0] });
        console.log("downloading", rest[0], "into", folder);
        break;
      }
      case "shot": {
        const { data } = await session.send("Page.captureScreenshot", { format: "png" });
        writeFileSync(rest[0], Buffer.from(data, "base64"));
        console.log("wrote", rest[0]);
        break;
      }
      case "cookies": {
        const { cookies } = await session.send("Network.getAllCookies");
        writeFileSync(rest[0], JSON.stringify(cookies, null, 2));
        console.log("wrote", rest[0], cookies.length, "cookies");
        break;
      }
      default:
        console.log("unknown command", command);
    }
  } finally {
    session.ws.close();
  }
}

// evaluate runs javascript in the page and gives the value back.
async function evaluate(session, code) {
  const { result, exceptionDetails } = await session.send("Runtime.evaluate", {
    expression: code,
    awaitPromise: true,
    returnByValue: true,
  });
  if (exceptionDetails) {
    return "the page says: " + (exceptionDetails.exception?.description || exceptionDetails.text);
  }
  return result.value;
}

// clipboard is what is in the clipboard right now.
function clipboard() {
  try {
    return execFileSync("wl-paste", ["--no-newline"], { encoding: "utf-8" });
  } catch {
    return "";
  }
}

await run(process.argv.slice(2));
