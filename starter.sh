# starter.sh: start sucrose on demo.db and set the variables for trying the API.
#
# Run it with "source" so the variables stay in your shell:
#     source ./starter.sh
#
# It sets:
#   B        the API base URL, http://127.0.0.1:8080/api/v3
#   TOK_UP   access token of "phone"  (uploader)
#   TOK_FOL  access token of "parent" (follower)
#   JWT_UP   JWT of "phone"
#   JWT_FOL  JWT of "parent"
#   SEC_FOL  api-secret header for API v1 (SHA-1 of TOK_FOL), as xDrip+ sends it
#
# Access tokens are shown only once, so each run asks for new ones
# ("apiuser token"); the old tokens and their JWTs stop working.
# Stop the server with:  kill $SUCROSE_PID

SUCROSE_DB=${SUCROSE_DB:-demo.db}
SUCROSE_ADDR=${SUCROSE_ADDR:-127.0.0.1:8080}
B="http://$SUCROSE_ADDR/api/v3"

# Start the server unless one already answers.
if curl -s -o /dev/null "$B/version"; then
    echo "sucrose already running on $SUCROSE_ADDR"
else
    ./sucrose serve -db "$SUCROSE_DB" -addr "$SUCROSE_ADDR" >sucrose.log 2>&1 &
    SUCROSE_PID=$!
    for _ in 1 2 3 4 5 6 7 8 9 10; do
        curl -s -o /dev/null "$B/version" && break
        sleep 0.2
    done
    echo "sucrose started (pid $SUCROSE_PID, log in sucrose.log)"
fi

TOK_UP=$(./sucrose apiuser token -db "$SUCROSE_DB" phone | tail -1)
TOK_FOL=$(./sucrose apiuser token -db "$SUCROSE_DB" parent | tail -1)
JWT_UP=$(curl -s "http://$SUCROSE_ADDR/api/v2/authorization/request/$TOK_UP" | jq -r .token)
JWT_FOL=$(curl -s "http://$SUCROSE_ADDR/api/v2/authorization/request/$TOK_FOL" | jq -r .token)
SEC_FOL=$(printf '%s' "$TOK_FOL" | sha1sum | cut -d' ' -f1)
export B TOK_UP TOK_FOL JWT_UP JWT_FOL SEC_FOL SUCROSE_PID

echo "TOK_UP=$TOK_UP"
echo "TOK_FOL=$TOK_FOL"
echo "JWT_UP and JWT_FOL set. Try:"
echo "  curl -s -H \"Authorization: Bearer \$JWT_FOL\" \"\$B/entries?sort\\\$desc=date&limit=3\" | jq"
echo "  curl -s -H \"api-secret: \$SEC_FOL\" \"http://$SUCROSE_ADDR/api/v1/entries.json?count=3\" | jq"
echo "xDrip+ follow URL: http://$TOK_FOL@$SUCROSE_ADDR/"
echo "Web page: http://$SUCROSE_ADDR/  (user alice, password demo-sucrose-1)"
