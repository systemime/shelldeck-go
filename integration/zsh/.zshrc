# shelldeck shell integration for zsh: load the user's .zshrc, then report prompt/exit/cwd.
ZDOTDIR="$__sd_user_zdotdir"
# zsh 在读完 .zshenv 后把 HISTFILE 默认放到 $ZDOTDIR/.zsh_history（即集成目录）；改回用户目录
if [[ "$HISTFILE" == "$__sd_zdotdir/.zsh_history" ]]; then
  HISTFILE="$ZDOTDIR/.zsh_history"
fi
[ -f "$ZDOTDIR/.zshrc" ] && . "$ZDOTDIR/.zshrc"

__sd_precmd() {
  local ec=$?
  printf '\033]133;D;%s\007\033]633;P;Cwd=%s\007\033]133;A\007' "$ec" "$PWD"
}
autoload -Uz add-zsh-hook
add-zsh-hook precmd __sd_precmd
