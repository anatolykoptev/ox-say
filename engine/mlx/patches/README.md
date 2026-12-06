# oMLX patches

The notes MLX pack is the pinned upstream oMLX release plus the patches in this directory. Each patch comes from one upstream pull request, is numbered, and is applied in file-name order. The text header of a patch names its upstream pull request and commit.

Remove a patch when the pinned oMLX version already contains it.

No patches are carried at the moment: the grammar-singleton MTP patch (`0001-grammar-singleton-mtp`, upstream
jundot/omlx#5799) was removed when oMLX 0.8.5 contained it. The directory stays (a missing one is an error in
`lib.sh`), and the stages handle zero patches.
