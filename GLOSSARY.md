# Discord Wordle Bot

Tracks daily Wordle participation, sends reminders, archives results, and reports statistics for a Discord channel.

## Language

**Tracked user**:
A Discord user expected to post a **Submission** in each **Daily thread**, and who receives a **Reminder** when they have not. Removing a **Tracked user** stops tracking them while retaining their past **Submissions**.

**Daily thread**:
The Discord thread created each calendar day in the configured timezone for **Tracked users** to post their Wordle results.
_Avoid_: Wordle thread, channel

**Submission**:
A **Tracked user**'s Wordle or Scoredle result posted in a **Daily thread**.
_Avoid_: score post, entry

**Reminder**:
A bot message posted in today's **Daily thread** mentioning **Tracked users** who have not posted a **Submission** yet.

**History scan**:
Reading a **Daily thread** for a given date to record each **Tracked user**'s **Submission** (or absence) and any **Reminder** into history.

**Stats report**:
Aggregated performance metrics over a daily, weekly, monthly, or yearly period computed from recorded history.
