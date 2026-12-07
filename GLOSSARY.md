# Eino Agent

代码学习与项目分析场景的 AI Agent 后端。本文档定义项目内统一使用的领域语言；实现细节见代码与 `docs/adr/`。

## Language

### Agents

**Agent（智能体）**:
由模型驱动、可调用**工具**并产出**事件**的执行单元。本项目分**主 Agent**与**子 Agent**。
_Avoid_: Bot, assistant

**主 Agent（Main Agent）**:
对一次**会话**的输入负最终责任的 **Agent**；决定直接回答，还是调用**工具**或**子 Agent**。
_Avoid_: Orchestrator, router

**子 Agent（Sub-agent）**:
通过 **AgentTool** 暴露给**主 Agent** 的独立 **Agent**，专注一类任务，例如仓库分析或项目问答。
_Avoid_: Worker, helper agent

**AgentTool**:
把**子 Agent** 包装成**工具**供父 **Agent** 调用的适配器。
_Avoid_: Sub-agent tool, agent wrapper

**Tool（工具）**:
模型可调用的确定性能力，例如扫描仓库、读取文件、执行终端命令。
_Avoid_: Function, action

### Conversation

**Session（会话）**:
一段持续的对话上下文，保存消息历史与所属项目信息。
_Avoid_: Conversation, chat

**Profile（画像）**:
会话所属用户的背景信息（类型、水平、目标等），用于组装提示词。
_Avoid_: User, persona

**Turn（回合）**:
从一次用户输入到最终回答的完整过程，其间可包含多次**工具**调用。
_Avoid_: Request, step

**SSE Event（事件）**:
**Agent** 运行时产生、经 SSE 推送给客户端的结构化消息，例如工具调用、文本增量、中断。
_Avoid_: Chunk, message

### Safety & Control

**Workspace（工作区）**:
**工具**允许访问的文件系统根目录边界；所有路径必须落在其内。
_Avoid_: Sandbox, root

**Interrupt（中断）**:
**Agent** 在需要外部决策时暂停执行并产出中断**事件**。
_Avoid_: Pause, suspension

**Approval（审批）**:
用户对破坏性操作的批准或拒绝决定，记录在案并驱动**恢复**。
_Avoid_: Permission, confirmation

**Checkpoint（检查点）**:
**中断**时持久化的 **Agent** 运行状态，用于之后**恢复**执行。
_Avoid_: Snapshot, savepoint

**Resume（恢复）**:
基于**检查点**从中断点继续执行**Agent**。
_Avoid_: Continue, retry

**ForceAnswer（强制回答）**:
当**工具**调用轮次达到迭代上限减一时，下一轮不再向模型暴露**工具**、强制其基于已有信息产出最终回答的机制。
_Avoid_: Fallback, cutoff

**Return Directly（直达返回）**:
**子 Agent** 的结果不再交回父 **Agent** 改写、直接作为最终回答返回给用户的模式。
_Avoid_: Early return, short-circuit
