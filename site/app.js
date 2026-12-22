import { verify } from "./verify.js";

const $ = (id) => document.getElementById(id);
const MAX = 50 * 1024 * 1024;

async function check() {
  const out = $("result");
  const text = $("log").value;
  const expected = $("head").value.trim().toLowerCase();
  out.className = "";
  out.textContent = "Checking...";
  try {
    if (!text.trim()) throw new Error("paste a log or choose a file first");
    const { events, head } = await verify(text);
    if (expected && expected !== head) throw new Error(`the chain is consistent but its head is ${head}, not the expected one`);
    out.className = "ok";
    out.textContent = `OK: ${events} events, head ${head}` +
      (expected ? " (matches)" : ". Compare it with a head you kept elsewhere: a cut tail is invisible without one.");
  } catch (error) {
    out.className = "bad";
    out.textContent = `FAILED: ${error.message}`;
  }
}

$("check").addEventListener("click", check);
$("sample").addEventListener("click", async () => {
  $("log").value = await (await fetch("sample-log.ndjson")).text();
  check();
});
$("file").addEventListener("change", async (event) => {
  const file = event.target.files[0];
  if (!file) return;
  if (file.size > MAX) {
    $("result").className = "bad";
    $("result").textContent = "FAILED: file is larger than 50 MB; use guardctl verify";
    return;
  }
  $("log").value = await file.text();
  check();
});
