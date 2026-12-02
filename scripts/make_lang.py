#!/usr/bin/env python3
"""Generate pagent.lang for the TOS App Center (26 locales, English fill).

Run after editing NAME/AUTHOR/DESC below: `python3 scripts/make_lang.py`
"""
NAME_EN = "pagent"
AUTHOR = "ericbyz"
DESC_EN = (
    "Self-hosted NAS AI assistant built on the pi agent runtime. Streaming "
    "chat with OpenAI/Anthropic/Google-compatible models (cloud or local), "
    "an open skill system (built-in, uploaded, git/npm) with a visible "
    "tool-permission policy, and file access under per-call confirmation. "
    "No Node.js required; pinned pi binary plus a static Go host. Web UI at "
    "http://<NAS>:18260."
)
NOTE_EN = ("1. Original app; embeds the pi agent runtime v1.7.0 "
           "(https://github.com/earendil-works/pi, MIT).")

PRIMARY = [
    ("zh-cn", "pagent",
     "基于 pi Agent 运行时的 NAS 自托管 AI 助手。流式对话支持 OpenAI/Anthropic/"
     "Google 兼容模型(云端或本地);开放的技能体系(内置、上传、git/npm 安装),"
     "工具权限策略透明可控;文件访问逐次确认。无需系统 Node.js,内置 pi 独立二进制"
     "与静态 Go 宿主。网页控制台 http://<NAS>:18260。"),
    ("zh-hk", "pagent",
     "基於 pi Agent 運行時的 NAS 自託管 AI 助手。串流對話支援 OpenAI/Anthropic/"
     "Google 相容模型(雲端或本地);開放嘅技能體系(內置、上載、git/npm 安裝),"
     "工具權限策略透明可控;檔案存取逐次確認。無需系統 Node.js,內置 pi 獨立二進制"
     "與靜態 Go 宿主。網頁控制台 http://<NAS>:18260。"),
]

ORDER = ["zh-cn", "zh-hk", "en-us", "ko-kr", "ja-jp", "de-de", "fr-fr", "it-it",
         "es-es", "hu-hu", "pl-pl", "tr-tr", "ru-ru", "pt-pt", "cs-cz", "da-dk",
         "nl-nl", "nb-no", "sv-se", "el-gr", "ro-ro", "th-th", "vi-vn", "id-id",
         "ar-sa", "he-il"]

NATIVE = {
    "ja-jp": "piエージェントランタイム上のNAS向けセルフホストAIアシスタント。"
             "OpenAI/Anthropic/Google互換モデルとのストリーミング対話、"
             "可視化されたツール権限ポリシー付きのオープンスキル体系、"
             "確認付きファイルアクセスを提供。Node.js不要。"
             "Web UI: http://<NAS>:18260",
    "ko-kr": "pi 에이전트 런타임 기반의 NAS 셀프호스팅 AI 어시스턴트입니다. "
             "OpenAI/Anthropic/Google 호환 모델 스트리밍 대화, "
             "도구 권한 정책이 투명한 오픈 스킬 시스템, "
             "호출 단위 확인 파일 접근을 제공합니다. Node.js 불필요. "
             "웹 UI: http://<NAS>:18260",
    "de-de": "Selbst gehosteter KI-Assistent für NAS auf Basis der pi-Agent-Runtime. "
             "Streaming-Chat mit OpenAI-/Anthropic-/Google-kompatiblen Modellen, "
             "offenes Skill-System mit sichtbarer Tool-Berechtigungsrichtlinie, "
             "Dateizugriff nur nach Bestätigung. Ohne Node.js. "
             "Web-UI: http://<NAS>:18260",
    "fr-fr": "Assistant IA auto-hébergé pour NAS, bâti sur le runtime d'agent pi. "
             "Chat en streaming avec modèles compatibles OpenAI/Anthropic/Google, "
             "système de compétences ouvert avec politique d'outils visible, "
             "accès fichiers après confirmation. Sans Node.js. "
             "Interface : http://<NAS>:18260",
    "es-es": "Asistente de IA autoalojado para NAS basado en el runtime de agente pi. "
             "Chat en streaming con modelos compatibles OpenAI/Anthropic/Google, "
             "sistema de habilidades abierto con política de herramientas visible, "
             "acceso a archivos con confirmación por llamada. Sin Node.js. "
             "Interfaz web: http://<NAS>:18260",
    "ru-ru": "Самостоятельно размещённый ИИ-ассистент для NAS на базе агентской "
             "среды pi. Потоковый чат с моделями, совместимыми с OpenAI/Anthropic/"
             "Google, открытая система навыков с прозрачной политикой инструментов "
             "и доступом к файлам с подтверждением. Без Node.js. "
             "Веб-интерфейс: http://<NAS>:18260",
}


def render(out_path="pagent.lang"):
    lines = []
    for loc in ORDER:
        name, desc = NAME_EN, NATIVE.get(loc, DESC_EN)
        for l, n, d in PRIMARY:
            if l == loc:
                name, desc = n, d
                break
        note = NOTE_EN
        lines += [f"[{loc}]", f'name = "{name}"', f'auth = "{AUTHOR}"',
                  f'descript = "{desc}"', f'note = "{note}"', ""]
    open(out_path, "w", encoding="utf-8", newline="\n").write("\n".join(lines))
    print("wrote", out_path, len(ORDER), "locales")


if __name__ == "__main__":
    render()
