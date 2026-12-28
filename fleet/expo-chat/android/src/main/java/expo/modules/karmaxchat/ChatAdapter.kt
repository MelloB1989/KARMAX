package expo.modules.karmaxchat

import android.view.View
import android.view.ViewGroup
import androidx.recyclerview.widget.DiffUtil
import androidx.recyclerview.widget.ListUpdateCallback
import androidx.recyclerview.widget.RecyclerView

class ChatAdapter(private val stage: Stage, private val bound: (View, Row) -> Unit) :
  RecyclerView.Adapter<ChatAdapter.Holder>() {
  class Holder(val view: View) : RecyclerView.ViewHolder(view)

  var rows: List<Row> = emptyList()
    private set

  override fun getItemCount() = rows.size

  override fun getItemViewType(position: Int) = when (rows[position]) {
    is Row.Text -> 0
    is Row.Code -> 1
    is Row.Table -> 2
    is Row.Rule -> 3
    is Row.Mine -> 4
    is Row.Work -> 5
    is Row.Ask -> 6
    is Row.Card -> 7
    is Row.Notice -> 8
    is Row.Day -> 9
    is Row.Figure -> 10
  }

  override fun onCreateViewHolder(parent: ViewGroup, viewType: Int): Holder {
    val view: View = when (viewType) {
      0 -> TextRowView(stage)
      1 -> CodeRowView(stage)
      2 -> TableRowView(stage)
      3 -> RuleRowView(stage)
      4 -> MineRowView(stage)
      5 -> WorkRowView(stage)
      6 -> AskRowView(stage)
      7 -> ProposalRowView(stage)
      8 -> NoticeRowView(stage)
      9 -> DayRowView(stage)
      else -> FigureRowView(stage)
    }
    view.layoutParams =
      RecyclerView.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
    return Holder(view)
  }

  override fun onBindViewHolder(holder: Holder, position: Int) = bind(holder.view, rows[position])

  private fun bind(view: View, row: Row) {
    (view as RowView).bind(row)
    bound(view, row)
  }

  /**
   * Usually only the end is another one, often only one row of it: then its view is told
   * directly, and the list itself does not have to be laid out.
   */
  fun submit(next: List<Row>, list: RecyclerView) {
    val old = rows
    var head = 0
    val least = minOf(old.size, next.size)
    while (head < least && same(old[head], next[head])) head++
    var tail = 0
    while (tail < least - head && same(old[old.size - 1 - tail], next[next.size - 1 - tail])) tail++
    val before = old.subList(head, old.size - tail)
    val after = next.subList(head, next.size - tail)
    if (before.isEmpty() && after.isEmpty()) {
      rows = next
      return
    }
    val pending = list.hasPendingAdapterUpdates() || list.isComputingLayout
    rows = next
    if (before.size == after.size && before.indices.all { alike(before[it], after[it]) }) {
      after.forEachIndexed { i, row ->
        if (same(before[i], row)) return@forEachIndexed
        val holder = if (pending) null else list.findViewHolderForAdapterPosition(head + i) as Holder?
        if (holder != null) bind(holder.view, row) else notifyItemChanged(head + i, PART)
      }
      return
    }
    val result = DiffUtil.calculateDiff(object : DiffUtil.Callback() {
      override fun getOldListSize() = before.size
      override fun getNewListSize() = after.size
      override fun areItemsTheSame(a: Int, b: Int) = alike(before[a], after[b])
      override fun areContentsTheSame(a: Int, b: Int) = same(before[a], after[b])
      override fun getChangePayload(a: Int, b: Int) = PART
    }, false)
    result.dispatchUpdatesTo(object : ListUpdateCallback {
      override fun onInserted(position: Int, count: Int) = notifyItemRangeInserted(head + position, count)
      override fun onRemoved(position: Int, count: Int) = notifyItemRangeRemoved(head + position, count)
      override fun onMoved(from: Int, to: Int) = notifyItemMoved(head + from, head + to)
      override fun onChanged(position: Int, count: Int, payload: Any?) =
        notifyItemRangeChanged(head + position, count, payload)
    })
  }

  private fun same(a: Row, b: Row) = a === b || a == b
  private fun alike(a: Row, b: Row) = a.javaClass === b.javaClass && a.key == b.key

  private companion object {
    val PART = Any()
  }
}
