import { api, type Runner, type RunnerCheck } from "./api";
import { Component, h, value, type Child } from "./dom";
import { permissionText } from "./format";
import { t } from "./i18n";
import { Button, ErrorText, Field, Mark, Modal } from "./ui";

// 新建运行器时编辑框里的示例。字段的含义和预设的写法一样,见 bugu runner show 的输出。
const EXAMPLE = `{
  "name": "my-tool",
  "title": "My tool",
  "command": ["my-tool", "--print"],
  "prompt_via": "stdin",
  "permissions": {
    "read_only": [],
    "write_cwd": []
  },
  "check": ["my-tool", "--version"]
}`;

const message = (err: unknown) => (err instanceof Error ? err.message : String(err));

// 编辑中的配置。name 为 null 表示新建,保存时以配置里的 name 为准;
// 修改时保存到原来的名字,配置里的 name 改了由后台拒绝,不会悄悄另存一份。
interface Editing {
  name: string | null;
  text: string;
  error: string;
}

// RunnersSection 是设置页里的"运行器"(G7):列出、检查,用 JSON 编辑框新建和修改,删除自己加的配置。
export class RunnersSection extends Component {
  static readonly tag = "bugu-runners";
  private runners: Runner[] | null = null;
  private checks = new Map<string, RunnerCheck | "checking">();
  private editing: Editing | null = null;
  private error = "";

  protected connected() {
    this.reload();
  }

  private async reload() {
    try {
      this.runners = await api<Runner[]>("GET", "/runners");
      this.error = "";
    } catch (err) {
      this.error = message(err);
    }
    this.update();
  }

  private async check(name: string) {
    this.checks.set(name, "checking");
    this.update();
    try {
      this.checks.set(name, await api<RunnerCheck>("POST", `/runners/${encodeURIComponent(name)}/check`));
    } catch (err) {
      this.checks.set(name, { name, ok: false, detail: message(err) });
    }
    this.update();
  }

  private checkAll = () => {
    for (const r of this.runners ?? []) this.check(r.name);
  };

  private async edit(name: string | null) {
    if (name === null) {
      this.editing = { name, text: EXAMPLE, error: "" };
    } else {
      try {
        const config = await api<unknown>("GET", "/runners/" + encodeURIComponent(name));
        this.editing = { name, text: JSON.stringify(config, null, 2), error: "" };
      } catch (err) {
        this.error = message(err);
      }
    }
    this.update();
  }

  private save = async (e: Event) => {
    e.preventDefault();
    const editing = this.editing!;
    let config: { name?: unknown };
    try {
      config = JSON.parse(editing.text);
    } catch (err) {
      editing.error = t("配置不是合法的 JSON:{error}", { error: message(err) });
      this.update();
      return;
    }
    const name = editing.name ?? (typeof config?.name === "string" ? config.name : "");
    if (!name) {
      editing.error = t("配置里要有 name,作为运行器的名字。");
      this.update();
      return;
    }
    // 新建时撞上已有的名字不悄悄替换;要改已有的运行器,用它那一行的"编辑"。
    if (editing.name === null && this.runners?.some((r) => r.name === name)) {
      editing.error = t("已经有名为 {name} 的运行器。换一个名字,或者关掉这里,点它那一行的\"编辑\"。", { name });
      this.update();
      return;
    }
    try {
      await api("PUT", "/runners/" + encodeURIComponent(name), config);
      this.editing = null;
      this.checks.delete(name);
      await this.reload();
    } catch (err) {
      editing.error = message(err);
      this.update();
    }
  };

  private async deleteRunner(r: Runner) {
    const question = r.overrides
      ? t("恢复预设 {name}?你保存的同名配置会被删除。", { name: r.name })
      : t("删除运行器 {name}?用到它的任务下次运行时会因找不到运行器而失败。", { name: r.name });
    if (!confirm(question)) return;
    try {
      await api("DELETE", "/runners/" + encodeURIComponent(r.name));
      this.checks.delete(r.name);
      await this.reload();
    } catch (err) {
      this.error = message(err);
      this.update();
    }
  }

  private row(r: Runner): Child {
    const check = this.checks.get(r.name);
    const source = r.preset ? t("预设") : r.overrides ? t("覆盖预设") : t("自定义");
    return h(
      "li",
      { key: r.name },
      h("span", { class: "mono" }, r.name),
      r.title && r.title !== r.name && h("span", { class: "muted" }, r.title),
      h("span", { class: "muted" }, source),
      h("span", { class: "muted" }, r.agent ? t("AI 命令行") : t("普通命令")),
      r.permissions && r.permissions.length > 0 && h("span", { class: "muted" }, t("权限:{levels}", { levels: r.permissions.map(permissionText).join(" / ") })),
      check === "checking" && Mark("spin ink", t("检查中")),
      check && check !== "checking" && [Mark(check.ok ? "solid ok" : "solid bad", check.ok ? t("可用") : t("不可用")), check.detail && h("span", { class: "muted detail" }, check.detail)],
      h("span", { class: "spacer" }),
      // 按钮放在一组里,结果说明很长时一起换行,不拆开。
      h(
        "span",
        { class: "runner-actions" },
        Button({ onclick: () => this.check(r.name), disabled: check === "checking" }, t("检查")),
        Button({ onclick: () => this.edit(r.name) }, t("编辑")),
        !r.preset && Button({ variant: "danger", onclick: () => this.deleteRunner(r) }, r.overrides ? t("恢复预设") : t("删除")),
      ),
    );
  }

  private dialog(editing: Editing): Child {
    const close = () => {
      this.editing = null;
      this.update();
    };
    return Modal(
      { onClose: close },
      h(
        "form",
        { onsubmit: this.save, class: "runner-form" },
        h("div", { class: "head" }, h("h2", null, editing.name === null ? t("新建运行器") : t("修改运行器 {name}", { name: editing.name }))),
        Field(
          { label: t("配置(JSON)"), hint: t("command 是启动命令和固定参数;prompt_via 是提示词的传递方式,取 arg、stdin 或 file;permissions 写各权限级别额外加的参数;output 可选,声明 JSON 输出和最终结果、花费、会话编号所在的字段。和自带预设的写法一样。") },
          h("textarea", {
            rows: 16,
            spellcheck: false,
            value: editing.text,
            oninput: (e: Event) => {
              editing.text = value(e);
            },
          }),
        ),
        h("div", { class: "actions" }, Button({ type: "submit", variant: "primary" }, t("保存")), Button({ onclick: close }, t("取消")), ErrorText(editing.error)),
      ),
    );
  }

  render(): Child {
    const runners = this.runners;
    return h(
      "fieldset",
      null,
      h("legend", null, t("运行器")),
      h("p", { class: "muted" }, t("AI 命令行步骤用运行器启动工具。自带的预设可以直接用,也可以保存一份同名的配置覆盖它。")),
      runners && runners.length > 0 && h("ul", { class: "hosts runners" }, runners.map((r) => this.row(r))),
      h("div", { class: "runner-actions" }, Button({ onclick: () => this.edit(null) }, t("新建运行器")), runners && runners.length > 0 && Button({ onclick: this.checkAll, disabled: [...this.checks.values()].includes("checking") }, t("全部检查"))),
      ErrorText(this.error),
      this.editing && this.dialog(this.editing),
    );
  }
}

customElements.define(RunnersSection.tag, RunnersSection);
