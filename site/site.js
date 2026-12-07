document.querySelectorAll(".copy").forEach((btn) => {
  const status = btn.parentElement.querySelector("[role=status]");
  let timer;
  btn.hidden = false;
  btn.addEventListener("click", async () => {
    const pre = document.getElementById(btn.dataset.copy);
    let msg = "Copied";
    try {
      await navigator.clipboard.writeText(pre.textContent);
    } catch {
      getSelection().selectAllChildren(pre);
      msg = "Selected, press copy";
    }
    btn.textContent = msg;
    if (status) status.textContent = msg;
    clearTimeout(timer);
    timer = setTimeout(() => {
      btn.textContent = "Copy";
      if (status) status.textContent = "";
    }, 1600);
  });
});
